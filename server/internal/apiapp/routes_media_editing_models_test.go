package apiapp

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

const editingCatalogPath = "/api/v1/media/editing-models"
const editingConfigPath = "/api/v1/media/editing-model?provisioningVersion=3&modelId="

func TestVideoEditingTeamPolicySummary(t *testing.T) {
	f := newTenantFixture(t)
	installAnalysisModel(t, f.apiFixture, "editor", false)
	configureEditingFixture(t, f.apiFixture, "editor", true, "low", "medium", "max")
	installAnalysisModel(t, f.apiFixture, "no-tools", true)
	configureEditingFixture(t, f.apiFixture, "no-tools", false, "high")
	if _, err := f.store.SaveTeamPolicy(context.Background(), store.TeamPolicyRecord{TeamID: f.team.ID, AllowedModelIDs: []string{"no-tools"}}); err != nil {
		t.Fatal(err)
	}
	path := "/console/api/teams/" + f.team.ID + "/policy"
	if rec := f.do("GET", path, f.otherCookie, ""); rec.Code != 403 {
		t.Fatal("cross-team policy exposed")
	}
	rec := f.do("GET", path, f.adminCookie, "")
	if rec.Code != 200 {
		t.Fatalf("policy status: %d", rec.Code)
	}
	got := map[string]any{}
	for _, entry := range dataOf(t, rec)["availableModels"].([]any) {
		item := entry.(map[string]any)
		if len(item) > 3 {
			t.Fatal("private fields exposed")
		}
		if editing, ok := item["editing"]; ok {
			got[item["modelId"].(string)] = editing
		}
	}
	want := map[string]any{
		"editor":   map[string]any{"available": true, "reasoningLevels": []any{"low", "medium"}},
		"no-tools": map[string]any{"available": false, "reasoningLevels": []any{"high"}, "unavailableReason": "tool_call_required"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("incorrect editing capability summary")
	}
}

func configureEditingFixture(t *testing.T, f *apiFixture, id string, tools bool, levels ...string) {
	t.Helper()
	cfg := emptyModelCapabilityConfig()
	cfg.Properties.ContextWindow = 128000
	cfg.Properties.SupportsToolCall = tools
	cfg.OptionSpecs.MaxOutputTokens.Max = 32000
	if len(levels) > 0 {
		cfg.OptionSpecs.ReasoningLevel = &modelReasoningLevel{Values: levels, Map: "{'reasoning_effort':reasoningLevel}"}
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.SetModelConfig(context.Background(), id, "manual", raw); err != nil {
		t.Fatal(err)
	}
}

func TestVideoEditingModelsToolsWithoutImageOrHigh(t *testing.T) {
	f, token, team := newUserConfigPolicyFixture(t)
	installAnalysisModel(t, f, "model-a", false)
	configureEditingFixture(t, f, "model-a", true, "low", "medium", "max")
	configureEditingFixture(t, f, "model-b", false, "high")
	for _, path := range []string{editingCatalogPath, editingConfigPath + "model-a"} {
		if w := sourceRequest(f, "", "GET", path, nil); w.Code != 401 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("auth: %d", w.Code)
		}
	}
	w := sourceRequest(f, token, "GET", editingCatalogPath, nil)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), token) {
		t.Fatalf("catalog: %d", w.Code)
	}
	data := dataOf(t, w)
	models := data["models"].([]any)
	if len(models) != 2 || data["defaultModelId"] != "model-a" {
		t.Fatal(data)
	}
	for _, item := range models {
		m := item.(map[string]any)
		switch m["id"] {
		case "model-a":
			if m["available"] != true || !reflect.DeepEqual(m["reasoningLevels"], []any{"low", "medium"}) {
				t.Fatal(m)
			}
		case "model-b":
			if m["available"] != false || m["unavailableReason"] != "tool_call_required" {
				t.Fatal(m)
			}
		default:
			t.Fatal("unexpected model")
		}
	}
	for _, level := range []string{"", "low", "medium"} {
		path := editingConfigPath + "model-a"
		if level != "" {
			path += "&thoughtLevel=" + level
		}
		response := sourceRequest(f, token, "GET", path, nil)
		if response.Code != 200 || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("config: %d", response.Code)
		}
		envelope := requireProvisioningVersion(t, response, 3)
		personal := envelope["personalConfig"].(map[string]any)
		selection := personal["defaultModelSelection"].(map[string]any)
		if selection["modelId"] != "model-a" || selection["providerId"] != platformProviderID {
			t.Fatal("wrong selection")
		}
		if level == "" {
			if _, exists := selection["options"]; exists {
				t.Fatal("default reasoning overridden")
			}
		} else if selection["options"].(map[string]any)["reasoningLevel"] != level {
			t.Fatal("wrong reasoning")
		}
		rules := personal["providerConfigRules"].(map[string]any)["providerRules"].([]any)
		config := rules[0].(map[string]any)["config"].(map[string]any)
		if len(rules) != 1 || config["access"].(map[string]any)["apiKey"] != token || len(envelope["credentials"].([]any)) != 0 || !reflect.DeepEqual(config["personalModelIds"], []any{"model-a"}) {
			t.Fatal("wrong credential or model boundary")
		}
	}
	if w := sourceRequest(f, token, "GET", "/api/v1/media/analysis-model?vision=0&modelId=model-a", nil); w.Code != 503 {
		t.Fatal("analysis must still require high")
	}
	for _, path := range []string{
		"/api/v1/media/editing-model?modelId=model-a",
		"/api/v1/media/editing-model?provisioningVersion=1&modelId=model-a",
	} {
		if response := sourceRequest(f, token, "GET", path, nil); response.Code != 400 {
			t.Fatalf("unsupported envelope version: %d", response.Code)
		}
	}
	for suffix, status := range map[string]int{"": 400, "missing": 503, "model-b": 503, "model-a&thoughtLevel=high": 503, "model-a&thoughtLevel=max": 400, "model-a&thoughtLevel=": 400, "model-a&thoughtLevel=low&thoughtLevel=high": 400, "model-a&modelId=model-b": 400, "model-a&provisioningVersion=1": 400} {
		response := sourceRequest(f, token, "GET", editingConfigPath+suffix, nil)
		if response.Code != status || strings.Contains(response.Body.String(), "envelope") {
			t.Errorf("suffix %q: %d", suffix, response.Code)
		}
	}
	if _, err := f.store.SaveTeamPolicy(context.Background(), store.TeamPolicyRecord{TeamID: team, AllowedModelIDs: []string{"model-b"}}); err != nil {
		t.Fatal(err)
	}
	denied := sourceRequest(f, token, "GET", editingConfigPath+"model-a", nil)
	if denied.Code != 503 {
		t.Fatal("revoked model granted")
	}
	restricted := dataOf(t, sourceRequest(f, token, "GET", editingCatalogPath, nil))
	if len(restricted["models"].([]any)) != 1 || restricted["defaultModelId"] != nil || restricted["models"].([]any)[0].(map[string]any)["id"] != "model-b" {
		t.Fatal(restricted)
	}
}

func TestVideoEditingModelsDefaultOnlyAndUnavailableReasons(t *testing.T) {
	f, token, team := newUserConfigPolicyFixture(t)
	installAnalysisModel(t, f, "model-a", false)
	configureEditingFixture(t, f, "model-a", true)
	configureEditingFixture(t, f, "model-b", true, "low", "high")
	data := dataOf(t, sourceRequest(f, token, "GET", editingCatalogPath, nil))
	for _, item := range data["models"].([]any) {
		m := item.(map[string]any)
		if m["id"] == "model-a" && (m["available"] != true || !reflect.DeepEqual(m["reasoningLevels"], []any{})) {
			t.Fatal(m)
		}
		if m["id"] == "model-b" && m["unavailableReason"] != "upstream_unavailable" {
			t.Fatal(m)
		}
	}
	if w := sourceRequest(f, token, "GET", editingConfigPath+"model-a", nil); w.Code != 200 {
		t.Fatal("default-only model rejected")
	}
	if w := sourceRequest(f, token, "GET", editingConfigPath+"model-a&thoughtLevel=high", nil); w.Code != 503 {
		t.Fatal("unknown level accepted")
	}
	configureEditingFixture(t, f, "model-a", true, "high", "high")
	invalid := dataOf(t, sourceRequest(f, token, "GET", editingCatalogPath, nil))
	for _, item := range invalid["models"].([]any) {
		m := item.(map[string]any)
		if m["id"] == "model-a" && m["unavailableReason"] != "model_config_invalid" {
			t.Fatal(m)
		}
	}
	if _, err := f.store.SaveTeamPolicy(context.Background(), store.TeamPolicyRecord{TeamID: team, AllowedModelIDs: []string{"other"}}); err != nil {
		t.Fatal(err)
	}
	empty := dataOf(t, sourceRequest(f, token, "GET", editingCatalogPath, nil))
	if !reflect.DeepEqual(empty, map[string]any{"models": []any{}}) {
		t.Fatal(empty)
	}
}

func TestVideoEditingCapabilitiesFollowBoundProtocol(t *testing.T) {
	f, token, _ := newUserConfigPolicyFixture(t)
	ctx := context.Background()
	installAnalysisModel(t, f, "model-a", false)
	ciphertext, err := f.deps.SecretBox.Encrypt("fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
		Name: "fixture-responses", BaseURL: f.upstream.URL, Protocol: store.ProtocolOpenAIResponses,
		APIKeyCiphertext: ciphertext, Enabled: boolPointer(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpsertModel(ctx, store.UpsertModelInput{
		ModelID: "model-a", UpstreamProviderID: provider.ID, ProvideUpstreamProviderID: true,
		InputPricePerMtok: "1", OutputPricePerMtok: "2", Enabled: boolPointer(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetModelConfig(ctx, "model-a", modelConfigRecommended, nil); err != nil {
		t.Fatal(err)
	}
	admin, err := f.store.CreateUser(ctx, store.UserInput{Email: "editing-release@test.local", DisplayName: "发布者", PasswordHash: "x", Role: store.RoleRoot})
	if err != nil {
		t.Fatal(err)
	}
	release := json.RawMessage(`{"schemaVersion":1,"revision":1,"config":{"modelConfigRules":{
		"modelRules":[{"modelMatch":"model-a","config":{"properties":{"contextWindow":128000},"optionSpecs":{"maxOutputTokens":{"max":32000}}}}],
		"modelApiRules":[{"modelMatch":"model-a","apiTypeMatch":"openai-responses","config":{"properties":{"supportsToolCall":true},"optionSpecs":{"reasoningLevel":{"values":["medium"],"map":"{}"}}}}]
	}}}`)
	if _, err := f.store.InsertRelease(ctx, store.InsertReleaseInput{Revision: 1, Content: release, PublishedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ActivateRelease(ctx, 1); err != nil {
		t.Fatal(err)
	}
	catalog := dataOf(t, sourceRequest(f, token, "GET", editingCatalogPath, nil))
	if catalog["defaultModelId"] != "model-a" {
		t.Fatal("bound Responses model missing from default selection")
	}
	for _, entry := range catalog["models"].([]any) {
		model := entry.(map[string]any)
		if model["id"] == "model-a" && !reflect.DeepEqual(model["reasoningLevels"], []any{"medium"}) {
			t.Fatal("catalog capability did not match the Responses protocol")
		}
	}
	response := sourceRequest(f, token, "GET", editingConfigPath+"model-a&thoughtLevel=medium", nil)
	envelope := requireProvisioningVersion(t, response, 3)
	personal := envelope["personalConfig"].(map[string]any)
	rules := personal["modelConfigRules"].(map[string]any)["providerModelRules"].([]any)
	if len(rules) != 1 || rules[0].(map[string]any)["apiType"] != string(store.ProtocolOpenAIResponses) {
		t.Fatal("scoped envelope did not preserve the bound protocol")
	}
}
