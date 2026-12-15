package apiapp

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonHappyWanCatalogUsesEachDiscountGroupKey(t *testing.T) {
	f := newTenantFixture(t)
	ctx := t.Context()
	create := func(name, baseURL string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"name": name, "baseUrl": baseURL, "enabled": false})
		rec := f.do(http.MethodPost, "/console/api/providers", f.rootCookie, string(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("cannot stage provider %s: %d %s", name, rec.Code, rec.Body.String())
		}
		return dataOf(t, rec)["provider"].(map[string]any)["id"].(string)
	}
	sevenID := create("Tokon HappyWan七折", "https://tokon.tech")
	eightID := create("Tokon HappyWan八折", "https://tokon.tech/v1")
	otherID := create("Tokon other fixture", "https://tokon.tech")
	for _, body := range []string{
		`{"name":"HappyWan renamed"}`,
		`{"baseUrl":"https://tokon.tech.example.test"}`,
		`{"protocol":"anthropic-messages"}`,
	} {
		rec := f.do(http.MethodPatch, "/console/api/providers/"+sevenID, f.rootCookie, body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("reserved group accepted unsafe update %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do(http.MethodPost, "/console/api/providers", f.rootCookie,
		`{"name":"Tokon HappyWan七折","baseUrl":"https://tokon.tech.example.test","enabled":false}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved group accepted foreign URL on create: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodPost, "/console/api/providers/"+sevenID+"/test", f.rootCookie, `{"model":"happywan"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved group exposed generic model probing: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := f.store.UpsertModel(ctx, store.UpsertModelInput{
		ModelID: "happywan-gateway-safety", DisplayName: "Gateway safety test",
		InputPricePerMtok: "1", OutputPricePerMtok: "1",
	}); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(http.MethodPost, "/console/api/models/happywan-gateway-safety/routes", f.rootCookie,
		`{"providerId":"`+sevenID+`","enabled":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved group was accepted as a gateway route: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodPut, "/console/api/models/happywan-gateway-safety", f.rootCookie,
		`{"displayName":"Gateway safety test","inputPricePerMtok":"1","outputPricePerMtok":"1","upstreamProviderId":"`+sevenID+`"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved group was accepted as a legacy gateway binding: %d %s", rec.Code, rec.Body.String())
	}

	seven := media.Model{
		ID: "tokon-happywan-7-720p", Name: "HappyWan 七折 720p", Kind: "video",
		ProviderID: sevenID, Adapter: "tokon-happywan", UpstreamModel: "happywan",
		Resolutions: []string{"720p"}, MinDuration: 2, MaxDuration: 45, GenerateAudio: true,
		PriceVersion: "fixture", PriceMicro: 100, CostMicro: 90, BillingUnit: media.BillingUnitSecond,
	}
	eight := seven
	eight.ID, eight.Name, eight.ProviderID = "tokon-happywan-8-720p", "HappyWan 八折 720p", eightID
	sevenPrime, eightPrime := seven, eight
	sevenPrime.ID, sevenPrime.Name, sevenPrime.UpstreamModel = "tokon-happywan-prime-7-720p", "HappyWan Prime 七折 720p", "happywan-prime"
	eightPrime.ID, eightPrime.Name, eightPrime.UpstreamModel = "tokon-happywan-prime-8-720p", "HappyWan Prime 八折 720p", "happywan-prime"
	const consolePath = "/console/api/media/models"
	save := func(models ...media.Model) int {
		t.Helper()
		version := f.do(http.MethodGet, consolePath, f.rootCookie, "").Header().Get(mediaCatalogVersionHeader)
		raw, err := json.Marshal(models)
		if err != nil {
			t.Fatal(err)
		}
		return f.doForge(http.MethodPut, consolePath, f.rootCookie, string(raw), map[string]string{
			"Origin": f.deps.Env.PublicAPIOrigin, "Sec-Fetch-Site": "same-origin", "If-Match": version,
		}).Code
	}
	for name, change := range map[string]func(*media.Model){
		"wrong discount group": func(m *media.Model) { m.ProviderID = eightID },
		"other Tokon channel":  func(m *media.Model) { m.ProviderID = otherID },
		"unrelated model":      func(m *media.Model) { m.Adapter, m.UpstreamModel = "ark", "seedance-2.5" },
		"Ark on Tokon":         func(m *media.Model) { m.Adapter, m.ProviderID = "ark", otherID },
		"wrong resolution":     func(m *media.Model) { m.Resolutions = []string{"1080p"} },
		"multiple resolutions": func(m *media.Model) { m.Resolutions = []string{"720p", "480p"} },
		"per-request billing":  func(m *media.Model) { m.BillingUnit = media.BillingUnitRequest },
		"alternate channel": func(m *media.Model) {
			m.Routes = []media.ModelRoute{{ProviderID: eightID, Priority: 1, Weight: 1, Enabled: true}}
		},
		"missing input second pricing": func(m *media.Model) {
			m.VideoReference = &media.VideoReferenceCapability{MaxDurationSeconds: 45, MaxImages: 50, MaxAudioSeconds: 45, PriceMicro: 100}
		},
		"reference duration over limit": func(m *media.Model) {
			m.VideoReference = &media.VideoReferenceCapability{MaxDurationSeconds: 46, MaxImages: 8, MaxAudioSeconds: 45, PriceMicro: 100, InputSecondPricing: true}
		},
		"reference audio over limit": func(m *media.Model) {
			m.VideoReference = &media.VideoReferenceCapability{MaxDurationSeconds: 45, MaxImages: 8, MaxAudioSeconds: 46, PriceMicro: 100, InputSecondPricing: true}
		},
		"reference token price": func(m *media.Model) {
			m.VideoReference = &media.VideoReferenceCapability{MaxDurationSeconds: 45, MaxImages: 8, MaxAudioSeconds: 45, PriceMicro: 100, TokenPriceMicroPerMillion: 1, InputSecondPricing: true}
		},
		"output duration over limit": func(m *media.Model) {
			m.MinDuration, m.MaxDuration = 2, 46
		},
	} {
		t.Run(name, func(t *testing.T) {
			invalid := seven
			change(&invalid)
			if code := save(invalid); code != http.StatusBadRequest {
				t.Fatalf("catalog returned %d", code)
			}
		})
	}
	seven.MaxDuration = 45
	seven.VideoReference = &media.VideoReferenceCapability{
		MaxDurationSeconds: 45, MaxImages: 50, MaxAudioSeconds: 45,
		PriceMicro: 100, CostMicro: 80, InputSecondPricing: true,
	}
	if code := save(seven, eight, sevenPrime, eightPrime); code != http.StatusOK {
		t.Fatalf("valid staged catalog returned %d", code)
	}

	token := createDeviceTokenForTest(t, f.apiFixture, f.member.ID)
	aliases, err := ensureMediaAliases(ctx, f.store, []string{seven.ID, eight.ID, sevenPrime.ID, eightPrime.ID})
	if err != nil {
		t.Fatal(err)
	}
	visible := func(models ...media.Model) {
		t.Helper()
		rec := f.doForge(http.MethodGet, "/api/v1/media/overview", "", "", map[string]string{
			"Authorization": "Bearer " + token, "X-Mendao-Canvas-Version": "3",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("overview returned %d: %s", rec.Code, rec.Body.String())
		}
		rows := dataOf(t, rec)["models"].([]any)
		if len(rows) != len(models) {
			t.Fatalf("visible catalog has %d models, want %d", len(rows), len(models))
		}
		groups := map[string]bool{}
		for i, model := range models {
			row := rows[i].(map[string]any)
			group, _ := row["groupId"].(string)
			if row["id"] != aliases[model.ID] || group == "" || groups[group] || row["adapter"] != nil || row["providerId"] != nil {
				t.Fatalf("invalid public model entry %+v", row)
			}
			capabilities, _ := row["canvasCapabilities"].(map[string]any)
			isEight := model.ProviderID == eightID
			minimum := float64(4)
			if isEight {
				minimum = 2
			}
			if capabilities["generateAudio"] != isEight || capabilities["returnLastFrame"] != isEight || capabilities["audioOnlyReference"] != true {
				t.Fatalf("invalid HappyWan canvas capabilities %+v", capabilities)
			}
			if row["minDuration"] != minimum || row["maxDuration"] != float64(45) {
				t.Fatalf("invalid duration for %s: min=%v max=%v", model.ID, row["minDuration"], row["maxDuration"])
			}
			ref, _ := row["videoReference"].(map[string]any)
			if model.VideoReference != nil && (ref["inputSecondPricing"] != true || ref["maxDurationSeconds"] != float64(45) || ref["costMicro"] != nil) {
				t.Fatalf("invalid public input-second pricing %+v", ref)
			}
			groups[group] = true
		}
	}
	patch := func(providerID, body string) {
		t.Helper()
		rec := f.do(http.MethodPatch, "/console/api/providers/"+providerID, f.rootCookie, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("provider update returned %d: %s", rec.Code, rec.Body.String())
		}
	}
	visible()
	patch(sevenID, `{"apiKey":"seven-fixture"}`)
	patch(eightID, `{"apiKey":"eight-fixture"}`)
	visible()
	for _, model := range []media.Model{seven, eight} {
		if _, err := f.deps.Media.Provider(ctx, model); err == nil {
			t.Fatalf("inactive model resolved: %s", model.ID)
		}
	}
	patch(sevenID, `{"enabled":true}`)
	visible(seven, sevenPrime)
	patch(eightID, `{"enabled":true}`)
	visible(seven, eight, sevenPrime, eightPrime)
	for _, legacyVersion := range []string{"", "2"} {
		rec := f.doForge(http.MethodGet, "/api/v1/media/overview", "", "", map[string]string{
			"Authorization": "Bearer " + token, "X-Mendao-Canvas-Version": legacyVersion,
		})
		if rec.Code != http.StatusOK || len(dataOf(t, rec)["models"].([]any)) != 0 {
			t.Fatalf("legacy canvas version %q should omit HappyWan: %d %s", legacyVersion, rec.Code, rec.Body.String())
		}
	}
	for _, model := range []media.Model{seven, eight, sevenPrime, eightPrime} {
		wantKey := "seven-fixture"
		if model.ProviderID == eightID {
			wantKey = "eight-fixture"
		}
		provider, err := f.deps.Media.Provider(ctx, model)
		if err != nil || provider.Key != wantKey || provider.BaseURL != "https://tokon.tech" {
			t.Fatalf("unexpected provider for %s", model.ID)
		}
	}
	invalid := seven
	invalid.ProviderID = eightID
	if _, err := f.deps.Media.Provider(ctx, invalid); err == nil {
		t.Fatal("wrong group provider resolved")
	}
	if rec := f.do(http.MethodPatch, "/console/api/providers/"+sevenID, f.rootCookie, `{"baseUrl":"https://tokon.tech.example.test"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved group accepted a foreign URL: %d %s", rec.Code, rec.Body.String())
	}
	wrongBase := "https://tokon.tech.example.test"
	if _, err := f.store.UpdateUpstreamProvider(ctx, sevenID, store.UpdateUpstreamProviderPatch{BaseURL: &wrongBase}); err != nil {
		t.Fatal(err)
	}
	visible(eight, eightPrime)
	if _, err := f.deps.Media.Provider(ctx, seven); err == nil {
		t.Fatal("group credentials resolved for a foreign origin")
	}
	if rec := f.do(http.MethodGet, "/console/api/providers/"+sevenID+"/models", f.rootCookie, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved group could send a key to a foreign URL: %d %s", rec.Code, rec.Body.String())
	}
	patch(eightID, `{"apiKey":null}`)
	visible()
}
