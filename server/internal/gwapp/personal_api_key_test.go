package gwapp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/ratelimit"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func createGatewayPersonalAPIKey(t *testing.T, f *gatewayFixture, accountID string, createdAt time.Time, expiresAt *time.Time) (string, string) {
	t.Helper()
	token := crypto.GeneratePersonalAPIKey()
	id := uuid.NewString()
	if err := f.store.CreateAPIKey(context.Background(), store.APIKeyRecord{
		ID: id, UserID: f.userID, BillingAccountID: accountID, Name: "测试 Key",
		TokenHash: crypto.HashToken(token), TokenHint: token[len(token)-4:], CreatedAt: createdAt, ExpiresAt: expiresAt,
	}); err != nil {
		t.Fatal(err)
	}
	return token, id
}

func bindGatewayModelProvider(t *testing.T, f *gatewayFixture, modelID string, protocol store.UpstreamProtocol, ciphertext string) *store.UpstreamProviderRecord {
	t.Helper()
	ctx := context.Background()
	provider, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
		Name: modelID, BaseURL: f.upstream.URL, Protocol: protocol, APIKeyCiphertext: ciphertext,
	})
	if err != nil || provider == nil {
		t.Fatalf("创建供应商失败: %v", err)
	}
	if _, err := f.store.UpsertModel(ctx, store.UpsertModelInput{
		ModelID: modelID, DisplayName: modelID, InputPricePerMtok: "3", OutputPricePerMtok: "15",
		ProvideUpstreamProviderID: true, UpstreamProviderID: provider.ID,
	}); err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestPersonalAPIKeySettlesJSONAndStreamToItsWallet(t *testing.T) {
	f := newGatewayFixture(t, nil)
	ctx := context.Background()
	account := personalAccountForGateway(t, f, "1")
	if err := f.store.SetBillingMode(ctx, f.userID, "team"); err != nil {
		t.Fatal(err)
	}
	token, keyID := createGatewayPersonalAPIKey(t, f, account.ID, time.Now(), nil)
	secretBox, err := crypto.NewSecretBox(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := secretBox.Encrypt("provider-credential")
	if err != nil {
		t.Fatal(err)
	}
	f.engine = New(Deps{
		Store: f.store, Env: f.env, Now: time.Now, HTTPClient: f.upstream.Client(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), SecretBox: secretBox,
		RateLimiter: ratelimit.NewGatewayLimiter(nil),
	})
	bindGatewayModelProvider(t, f, "chat-model", store.ProtocolOpenAIChatCompletions, ciphertext)
	bindGatewayModelProvider(t, f, "responses-model", store.ProtocolOpenAIResponses, ciphertext)
	f.setHandler(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/responses" {
			w.Header().Set("content-type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":20,\"output_tokens\":100}}}\n\n")
			return
		}
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":20,"completion_tokens":100}}`)
	})
	for _, test := range []struct {
		path, body, responseType string
	}{
		{"/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":[{"type":"file","file":{"filename":"example.txt","file_data":"data:text/plain;base64,aGk="}}]}]}`, "application/json"},
		{"/v1/responses", `{"model":"responses-model","stream":true,"background":false,"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.test/image.png"},{"type":"input_file","file_url":"https://example.test/file.txt"}]}]}`, "text/event-stream"},
	} {
		rec := f.do(http.MethodPost, test.path, token, test.body)
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("content-type"), test.responseType) || !strings.Contains(rec.Body.String(), `"usage"`) {
			t.Fatalf("%s 转发失败: %d %s", test.path, rec.Code, rec.Body.String())
		}
		request, _ := f.upstreamRequest()
		if request == nil || request.URL.Path != test.path || request.Header.Get("authorization") != "Bearer provider-credential" || request.Header.Get("x-api-key") != "" {
			t.Fatal("上游请求应使用供应商凭据")
		}
	}
	usage, err := f.store.ListUsage(ctx, store.UsageFilter{TeamID: account.ID})
	if err != nil || len(usage) != 2 {
		t.Fatalf("个人账本用量异常: %+v %v", usage, err)
	}
	for _, record := range usage {
		if record.UserID != f.userID || record.TeamID != account.ID || record.APIKeyID != keyID || record.DeviceTokenID != "" ||
			record.Status != store.UsageStatusOk || record.CreditsMicro != 156000 {
			t.Fatalf("个人 Key 用量归属或收费错误: %+v", record)
		}
	}
	account, err = f.store.GetPersonalAccount(ctx, f.userID)
	if err != nil || account.UsedCredits != "0.00312000" || f.team().UsedCredits != "0.00000000" {
		t.Fatalf("个人与团队账本扣费错误: %+v %v", account, err)
	}
}

type catalogQueryStore struct {
	store.PlatformStore
	batches, singles int
	ids              []string
}

func (s *catalogQueryStore) ModelProtocolBindings(ctx context.Context, ids []string) (map[string][]store.ModelProtocolBinding, error) {
	s.batches++
	s.ids = ids
	return s.PlatformStore.ModelProtocolBindings(ctx, ids)
}

func (s *catalogQueryStore) ListUpstreamRoutes(ctx context.Context, id string, all bool) ([]store.UpstreamRouteRecord, error) {
	s.singles++
	return s.PlatformStore.ListUpstreamRoutes(ctx, id, all)
}

func (s *catalogQueryStore) GetUpstreamProvider(ctx context.Context, id string) (*store.UpstreamProviderRecord, error) {
	s.singles++
	return s.PlatformStore.GetUpstreamProvider(ctx, id)
}

func TestPersonalModelCatalogBatchesOnlyAllowedModels(t *testing.T) {
	var db *catalogQueryStore
	f := newGatewayFixture(t, func(_ *Env, f *gatewayFixture) {
		db = &catalogQueryStore{PlatformStore: f.store}
		f.store = db
	})
	account := personalAccountForGateway(t, f, "1")
	bindGatewayModelProvider(t, f, "ok", store.ProtocolOpenAIChatCompletions, "")
	bindGatewayModelProvider(t, f, "invalid", store.ProtocolOpenAIResponses, "invalid-ciphertext")
	bindGatewayModelProvider(t, f, "excluded", store.ProtocolOpenAIResponses, "")
	token, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{AllowedModels: []string{"ok", "invalid"}})
	rec := f.do(http.MethodGet, "/v1/models", token, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"id":"ok"`) || strings.Contains(rec.Body.String(), "invalid") || strings.Contains(rec.Body.String(), "excluded") {
		t.Fatal("目录未按协议、凭据和白名单过滤")
	}
	if db.batches != 1 || db.singles != 0 || len(db.ids) != 2 || !slices.Contains(db.ids, "ok") || !slices.Contains(db.ids, "invalid") {
		t.Fatalf("目录存储查询：批量 %d，逐项 %d，模型 %v", db.batches, db.singles, db.ids)
	}
	empty, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{AllowedModels: []string{"missing"}})
	for _, caller := range []string{empty, f.token} {
		if rec := f.do(http.MethodGet, "/v1/models", caller, ""); rec.Code != 200 || db.batches != 1 || db.singles != 0 {
			t.Fatal("空白名单结果和设备目录无需查询协议绑定")
		}
	}
}

func TestPersonalAPIKeyDiscoveryFiltersByAvailableProtocol(t *testing.T) {
	f := newGatewayFixture(t, nil)
	ctx := context.Background()
	account := personalAccountForGateway(t, f, "0")
	token, _ := createGatewayPersonalAPIKey(t, f, account.ID, time.Now(), nil)
	bindGatewayModelProvider(t, f, "claude-sonnet-4-5", store.ProtocolAnthropicMessages, "")
	bindGatewayModelProvider(t, f, "chat-model", store.ProtocolOpenAIChatCompletions, "")
	bindGatewayModelProvider(t, f, "responses-model", store.ProtocolOpenAIResponses, "")
	blocked := bindGatewayModelProvider(t, f, "blocked-model", store.ProtocolOpenAIResponses, "")
	if _, err := f.store.UpsertModel(ctx, store.UpsertModelInput{
		ModelID: "legacy-only", DisplayName: "legacy-only", InputPricePerMtok: "3", OutputPricePerMtok: "15",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateUpstreamRoute(ctx, store.CreateUpstreamRouteInput{
		ModelID: "blocked-model", ProviderID: blocked.ID, Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		token string
		want  int
	}{
		{token, 2},
		{f.token, 5},
	} {
		rec := f.do(http.MethodGet, "/v1/models", test.token, "")
		var response struct {
			Object string `json:"object"`
			Data   []struct {
				ID        string   `json:"id"`
				Endpoints []string `json:"supported_endpoints"`
			} `json:"data"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Object != "list" || len(response.Data) != test.want {
			t.Fatalf("模型目录错误: %d %s", rec.Code, rec.Body.String())
		}
		for _, model := range response.Data {
			if test.token != token {
				if model.Endpoints != nil {
					t.Fatal("设备模型目录返回了个人 Key 协议字段")
				}
				continue
			}
			want := map[string]string{"chat-model": "/v1/chat/completions", "responses-model": "/v1/responses"}[model.ID]
			if want == "" || len(model.Endpoints) != 1 || model.Endpoints[0] != want {
				t.Fatalf("个人目录模型协议错误: %s %v", model.ID, model.Endpoints)
			}
		}
	}
	assertOpenAIError(t, f.do(http.MethodPost, "/v1/chat/completions", token, `{"model":"legacy-only"}`), 404, "not_found_error")
}

func TestPersonalAPIKeyRejectsDeviceFeaturesAndInvalidKeys(t *testing.T) {
	f := newGatewayFixture(t, nil)
	ctx := context.Background()
	account := personalAccountForGateway(t, f, "0")
	token, keyID := createGatewayPersonalAPIKey(t, f, account.ID, time.Now(), nil)
	bindGatewayModelProvider(t, f, "chat-model", store.ProtocolOpenAIChatCompletions, "")

	assertAnthropicError(t, f.do(http.MethodPost, "/v1/messages", token, "{}"), 403, "permission_error")
	for _, test := range []struct{ method, path string }{
		{http.MethodGet, "/v1/responses/resp_example"},
		{http.MethodDelete, "/v1/responses/resp_example"},
		{http.MethodPost, "/v1/responses/resp_example/cancel"},
		{http.MethodGet, contracts.WebToolsCapabilitiesPath},
		{http.MethodPost, deepSeekSearchPath},
		{http.MethodPost, deepSeekFetchPath},
	} {
		assertOpenAIError(t, f.do(test.method, test.path, token, ""), 403, "permission_error")
	}
	for _, header := range []string{billingBindingHeader, media.AnalysisScopeHeader} {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("authorization", "Bearer "+token)
		req.Header.Set(header, "")
		rec := httptest.NewRecorder()
		f.engine.ServeHTTP(rec, req)
		assertOpenAIError(t, rec, 403, "permission_error")
	}
	for _, test := range []struct{ path, body string }{
		{"/v1/responses", `{"background":true}`},
		{"/v1/responses", `{"background":{}}`},
		{"/v1/responses", `{"previous_response_id":"resp_example"}`},
		{"/v1/responses", `{"conversation":{"id":"conv_example"}}`},
		{"/v1/responses", `{"prompt":{"id":"pmpt_example"}}`},
		{"/v1/responses", `{"input":[{"type":"item_reference","id":"msg_example"}]}`},
		{"/v1/responses", `{"input":[{"role":"user","content":[{"type":"input_file","file_id":"file_example"}]}]}`},
		{"/v1/responses", `{"input":[{"type":"function_call_output","output":[{"type":"input_file","file_id":"file_example"}]}]}`},
		{"/v1/responses", `{"tools":[{"type":"file_search","vector_store_ids":["vs_example"]}]}`},
		{"/v1/responses", `{"tools":[{"type":"code_interpreter","container":"cntr_example"}]}`},
		{"/v1/responses", `{"tools":[{"type":"code_interpreter","container":{"type":"auto","file_ids":["file_example"]}}]}`},
		{"/v1/responses", `{"tools":[{"type":"image_generation","input_image_mask":{"file_id":"file_example"}}]}`},
		{"/v1/responses", `{"tools":[{"type":"shell","environment":{"type":"container_reference","container_id":"cntr_example"}}]}`},
		{"/v1/chat/completions", `{"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file_example"}}]}]}`},
		{"/v1/chat/completions", `{"messages":[{"role":"assistant","audio":{"id":"audio_example"}}]}`},
	} {
		body := strings.Replace(test.body, "{", `{"model":"chat-model",`, 1)
		rec := f.do(http.MethodPost, test.path, token, body)
		assertOpenAIError(t, rec, 400, "invalid_request_error")
		if !strings.Contains(rec.Body.String(), "个人 API Key") {
			t.Fatalf("个人 Key 请求限制未命中: %s", rec.Body.String())
		}
	}
	assertOpenAIError(t, f.do(http.MethodPost, "/v1/chat/completions", token, `{"model":"chat-model"}`), 429, "rate_limit_error")

	now := time.Now()
	expired, _ := createGatewayPersonalAPIKey(t, f, account.ID, now.Add(-2*time.Hour), ptr(now.Add(-time.Hour)))
	assertOpenAIError(t, f.do(http.MethodGet, "/v1/models", expired, ""), 401, "authentication_error")
	if found, err := f.store.RevokeAPIKey(ctx, f.userID, keyID, now); err != nil || !found {
		t.Fatalf("吊销 Key 失败: %t %v", found, err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("x-api-key", f.token)
	rec := httptest.NewRecorder()
	f.engine.ServeHTTP(rec, req)
	assertOpenAIError(t, rec, 401, "authentication_error")
	if request, _ := f.upstreamRequest(); request != nil || f.team().UsedCredits != "0.00000000" {
		t.Fatal("拒绝的请求不应转发或扣费")
	}
}
