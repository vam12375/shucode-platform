package gwapp

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/ratelimit"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func int64Ptr(v int64) *int64 { return &v }

func createLimitedGatewayKey(t *testing.T, f *gatewayFixture, accountID string, limits store.APIKeyLimits) (string, string) {
	t.Helper()
	token := crypto.GeneratePersonalAPIKey()
	id := uuid.NewString()
	if err := f.store.CreateAPIKey(context.Background(), store.APIKeyRecord{
		ID: id, UserID: f.userID, BillingAccountID: accountID, Name: "限制 Key",
		TokenHash: crypto.HashToken(token), TokenHint: token[len(token)-4:], CreatedAt: time.Now().Add(-time.Minute),
		APIKeyLimits: limits,
	}); err != nil {
		t.Fatal(err)
	}
	return token, id
}

func useLimiterEngine(f *gatewayFixture) {
	f.engine = New(Deps{
		Store: f.store, Env: f.env, Now: time.Now, HTTPClient: f.upstream.Client(),
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		RateLimiter: ratelimit.NewGatewayLimiter(nil),
	})
}

func okChatUpstream(f *gatewayFixture) {
	f.setHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":20,"completion_tokens":100}}`)
	})
}

const chatBody = `{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}`

func TestPersonalAPIKeyIPListsAndModelAllowlist(t *testing.T) {
	f := newGatewayFixture(t, nil)
	account := personalAccountForGateway(t, f, "10")
	useLimiterEngine(f)
	bindGatewayModelProvider(t, f, "chat-model", store.ProtocolOpenAIChatCompletions, "")
	bindGatewayModelProvider(t, f, "other-model", store.ProtocolOpenAIChatCompletions, "")
	okChatUpstream(f)

	// httptest 请求的对端为 192.0.2.1；该地址不受信任代理影响。
	blocked, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{IPBlocklist: []string{"192.0.2.0/24"}})
	assertOpenAIError(t, f.do(http.MethodPost, "/v1/chat/completions", blocked, chatBody), 403, "permission_error")

	outside, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{IPAllowlist: []string{"203.0.113.0/24"}})
	assertOpenAIError(t, f.do(http.MethodPost, "/v1/chat/completions", outside, chatBody), 403, "permission_error")

	inside, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{
		IPAllowlist: []string{"192.0.2.1"}, AllowedModels: []string{"chat-model"},
	})
	if rec := f.do(http.MethodPost, "/v1/chat/completions", inside, chatBody); rec.Code != 200 {
		t.Fatalf("白名单内的请求应放行: %d %s", rec.Code, rec.Body.String())
	}
	assertOpenAIError(t, f.do(http.MethodPost, "/v1/chat/completions", inside,
		`{"model":"other-model","messages":[{"role":"user","content":"hi"}]}`), 403, "permission_error")

	// 模型目录同样只展示白名单内的模型。
	rec := f.do(http.MethodGet, "/v1/models", inside, "")
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Data) != 1 || list.Data[0].ID != "chat-model" {
		t.Fatalf("模型目录应按白名单过滤: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPersonalAPIKeyQuotaAndWindowRejectAfterSettlement(t *testing.T) {
	f := newGatewayFixture(t, nil)
	account := personalAccountForGateway(t, f, "10")
	useLimiterEngine(f)
	bindGatewayModelProvider(t, f, "chat-model", store.ProtocolOpenAIChatCompletions, "")
	okChatUpstream(f)

	// 单次请求计费 156000 micro：额度 156000 在首个请求结算后即用尽。
	capped, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{QuotaMicro: int64Ptr(156000)})
	if rec := f.do(http.MethodPost, "/v1/chat/completions", capped, chatBody); rec.Code != 200 {
		t.Fatalf("额度内首个请求应成功: %d %s", rec.Code, rec.Body.String())
	}
	rec := f.do(http.MethodPost, "/v1/chat/completions", capped, chatBody)
	assertOpenAIError(t, rec, 429, "rate_limit_error")
	if !strings.Contains(rec.Body.String(), "总额度") {
		t.Fatalf("应提示密钥总额度用尽: %s", rec.Body.String())
	}

	windowed, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{Window5hMicro: int64Ptr(156000)})
	if rec := f.do(http.MethodPost, "/v1/chat/completions", windowed, chatBody); rec.Code != 200 {
		t.Fatalf("窗口内首个请求应成功: %d", rec.Code)
	}
	rec = f.do(http.MethodPost, "/v1/chat/completions", windowed, chatBody)
	assertOpenAIError(t, rec, 429, "rate_limit_error")
	if rec.Header().Get("retry-after") == "" {
		t.Fatal("窗口限额拒绝应带 retry-after")
	}
}

func TestPersonalAPIKeyConcurrencyIsReleasedAfterEveryOutcome(t *testing.T) {
	f := newGatewayFixture(t, nil)
	account := personalAccountForGateway(t, f, "10")
	useLimiterEngine(f)
	bindGatewayModelProvider(t, f, "chat-model", store.ProtocolOpenAIChatCompletions, "")
	token, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{ConcurrencyLimit: 1})

	// 上游失败与成功交替：并发上限为 1，若任何路径未释放槽位，后续请求会被 429。
	for i, status := range []int{http.StatusInternalServerError, http.StatusOK, http.StatusBadRequest, http.StatusOK} {
		status := status
		f.setHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		})
		rec := f.do(http.MethodPost, "/v1/chat/completions", token, chatBody)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("第 %d 次请求被并发限制拒绝，说明前一次未释放槽位: %s", i+1, rec.Body.String())
		}
	}
}

func TestKeyAccountEndpoint(t *testing.T) {
	f := newGatewayFixture(t, nil)
	account := personalAccountForGateway(t, f, "10")
	useLimiterEngine(f)
	bindGatewayModelProvider(t, f, "chat-model", store.ProtocolOpenAIChatCompletions, "")
	okChatUpstream(f)
	token, keyID := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{
		QuotaMicro: int64Ptr(500_000_000), AllowedModels: []string{"chat-model"},
	})
	if rec := f.do(http.MethodPost, "/v1/chat/completions", token, chatBody); rec.Code != 200 {
		t.Fatalf("请求失败: %d", rec.Code)
	}

	rec := f.do(http.MethodGet, "/v1/account", token, "")
	var body struct {
		Object  string `json:"object"`
		Balance struct {
			Credits string `json:"credits"`
			Used    string `json:"used"`
		} `json:"balance"`
		Key struct {
			ID    string `json:"id"`
			Usage struct {
				Total    string `json:"total"`
				Window5h string `json:"window_5h"`
			} `json:"usage"`
			Limits struct {
				Quota         string   `json:"quota"`
				AllowedModels []string `json:"allowed_models"`
			} `json:"limits"`
		} `json:"key"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("自助查询失败: %d %s", rec.Code, rec.Body.String())
	}
	if body.Object != "account" || body.Key.ID != keyID || body.Key.Usage.Total != "0.00156000" || body.Key.Usage.Window5h != "0.00156000" ||
		body.Key.Limits.Quota != "5.00000000" || len(body.Key.Limits.AllowedModels) != 1 || body.Balance.Used != "0.00156000" || body.Balance.Credits != "9.99844000" {
		t.Fatalf("自助查询内容错误: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "token") || strings.Contains(rec.Body.String(), crypto.PersonalAPIKeyPrefix) {
		t.Fatalf("自助查询不得回显凭据: %s", rec.Body.String())
	}
	// 设备凭据与无凭据都不能调用。
	assertOpenAIError(t, f.do(http.MethodGet, "/v1/account", f.token, ""), 403, "permission_error")
	assertOpenAIError(t, f.do(http.MethodGet, "/v1/account", "", ""), 401, "authentication_error")
}

func TestCanonicalGatewayPath(t *testing.T) {
	for in, want := range map[string]string{
		"/v1/v1/messages":            "/v1/messages",
		"/v1/v1/v1/chat/completions": "/v1/chat/completions",
		"/messages":                  "/v1/messages",
		"/chat/completions":          "/v1/chat/completions",
		"/responses/resp_1/cancel":   "/v1/responses/resp_1/cancel",
		"/models":                    "/v1/models",
		"/v1/messages":               "/v1/messages",
		"/healthz":                   "/healthz",
		"/unknown":                   "/unknown",
		"/messagesx":                 "/messagesx",
	} {
		if got, _ := canonicalGatewayPath(in); got != want {
			t.Errorf("canonicalGatewayPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGatewayBaseURLTolerance(t *testing.T) {
	f := newGatewayFixture(t, nil)
	account := personalAccountForGateway(t, f, "10")
	useLimiterEngine(f)
	bindGatewayModelProvider(t, f, "chat-model", store.ProtocolOpenAIChatCompletions, "")
	okChatUpstream(f)
	token, _ := createLimitedGatewayKey(t, f, account.ID, store.APIKeyLimits{})
	for _, path := range []string{"/v1/chat/completions", "/chat/completions", "/v1/v1/chat/completions"} {
		if rec := f.do(http.MethodPost, path, token, chatBody); rec.Code != 200 {
			t.Fatalf("%s 应与规范路径等价: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	// 三次请求都走同一计费路径，各记一条用量。
	usage, err := f.store.ListUsage(context.Background(), store.UsageFilter{TeamID: account.ID})
	if err != nil || len(usage) != 3 {
		t.Fatalf("容错路径应各自计费一次: %d %v", len(usage), err)
	}
	if rec := f.do(http.MethodPost, "/nope", token, chatBody); rec.Code != http.StatusNotFound {
		t.Fatalf("未知路径应保持 404: %d", rec.Code)
	}
}
