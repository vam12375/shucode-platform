package apiapp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/gwapp"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestConsolePersonalAPIKeyLifecycle(t *testing.T) {
	const keys = "/console/api/api-keys"
	f := newAPIEmptyFixture(t)
	ctx := t.Context()
	const password = "local-api-key-fixture"
	hash, err := crypto.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	login := func(email string) (*store.UserRecord, string) {
		t.Helper()
		user, err := f.store.CreateUser(ctx, store.UserInput{Email: email, PasswordHash: hash, Role: store.RoleUser})
		if err != nil {
			t.Fatal(err)
		}
		rec := f.do("POST", "/console/api/auth/login", "", fmt.Sprintf(`{"email":%q,"password":%q}`, email, password))
		if rec.Code != http.StatusOK || sessionCookie(rec) == "" {
			t.Fatalf("login returned %d", rec.Code)
		}
		return user, sessionCookie(rec)
	}
	owner, cookie := login("api-key-owner@test.local")
	_, otherCookie := login("api-key-viewer@test.local")
	checkStatus := func(rec *httptest.ResponseRecorder, want int) {
		t.Helper()
		if rec.Code != want {
			t.Fatalf("status %d, want %d", rec.Code, want)
		}
	}
	checkStatus(f.do("GET", keys, "", ""), http.StatusUnauthorized)
	checkStatus(f.doForge("POST", keys, cookie, `{"name":"local"}`, map[string]string{"Authorization": "Bearer fixture"}), http.StatusForbidden)
	checkStatus(f.do("POST", keys, cookie, `{"name":"local","expiresInDays":1.5}`), http.StatusBadRequest)
	checkStatus(f.do("POST", keys, cookie, `{"name":"local","expiresInDays":0}`), http.StatusBadRequest)
	checkStatus(f.do("POST", keys, cookie, `{"name":"local","teamId":"other"}`), http.StatusBadRequest)

	create := func(body string) (string, map[string]any) {
		t.Helper()
		rec := f.do("POST", keys, cookie, body)
		checkStatus(rec, http.StatusCreated)
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("secret-bearing response must bypass caches")
		}
		data := dataOf(t, rec)
		return data["secret"].(string), data["key"].(map[string]any)
	}
	secret, first := create(`{"name":"  本地工具  "}`)
	secondSecret, second := create(`{"name":"第二把","expiresInDays":null}`)
	keyID := first["id"].(string)
	if !strings.HasPrefix(secret, crypto.PersonalAPIKeyPrefix) || secret == secondSecret || first["name"] != "本地工具" ||
		first["hint"] != crypto.PersonalAPIKeyPrefix+"…"+secret[len(secret)-6:] || second["expiresAt"] != nil {
		t.Fatal("unexpected public key metadata")
	}
	record, err := f.store.FindAPIKeyByHash(ctx, crypto.HashToken(secret))
	if err != nil || record == nil || record.UserID != owner.ID || record.ExpiresAt == nil ||
		record.ExpiresAt.Sub(record.CreatedAt) != 90*24*time.Hour {
		t.Fatal("key hash, owner or default expiration did not persist")
	}

	list := f.do("GET", keys, cookie, "")
	checkStatus(list, http.StatusOK)
	data := dataOf(t, list)
	if data["baseUrl"] != f.deps.Env.GatewayAPIBaseURL || len(data["keys"].([]any)) != 2 ||
		strings.Contains(list.Body.String(), secret) || strings.Contains(list.Body.String(), record.TokenHash) {
		t.Fatal("list did not return redacted metadata and base URL")
	}
	if len(dataOf(t, f.do("GET", keys, otherCookie, ""))["keys"].([]any)) != 0 {
		t.Fatal("another user can see the owner's keys")
	}
	checkStatus(f.do("GET", keys+"/"+keyID+"/usage", otherCookie, ""), http.StatusNotFound)
	checkStatus(f.do("POST", keys+"/"+keyID+"/revoke", otherCookie, ""), http.StatusNotFound)

	quota := "5"
	if _, err := f.store.UpdateTeam(ctx, record.BillingAccountID, store.UpdateTeamPatch{QuotaCredits: &quota}); err != nil {
		t.Fatal(err)
	}
	provider, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
		Name: "local-chat", BaseURL: f.upstream.URL, Protocol: store.ProtocolOpenAIChatCompletions,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpsertModel(ctx, store.UpsertModelInput{
		ModelID: "fixture-chat", DisplayName: "Local fixture", InputPricePerMtok: "1", OutputPricePerMtok: "2",
		ProvideUpstreamProviderID: true, UpstreamProviderID: provider.ID,
	}); err != nil {
		t.Fatal(err)
	}
	f.upstreamFn = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"fixture-completion","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`))
	}
	gateway := gwapp.New(gwapp.Deps{
		Store: f.store, Now: time.Now, Logger: f.deps.Logger, SecretBox: f.deps.SecretBox, HTTPClient: f.upstream.Client(),
		Env: &gwapp.Env{AllowPrivateUpstreamNetworks: true, UpstreamTimeoutMs: 5000, ReservationTTL: 10 * time.Minute},
	})
	gatewayRequest := func(method, path, secret, requestID, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-ID", requestID)
		rec := httptest.NewRecorder()
		gateway.ServeHTTP(rec, req)
		return rec
	}
	models := gatewayRequest("GET", "/v1/models", secret, "", "")
	checkStatus(models, http.StatusOK)
	if !strings.Contains(models.Body.String(), "fixture-chat") {
		t.Fatal("model discovery is missing the configured OpenAI model")
	}
	const chat = `{"model":"fixture-chat","messages":[{"role":"user","content":"hello"}]}`
	checkStatus(gatewayRequest("POST", "/v1/chat/completions", secret, "first-request", chat), http.StatusOK)
	checkStatus(gatewayRequest("POST", "/v1/chat/completions", secret, "second-request", chat), http.StatusOK)
	checkStatus(gatewayRequest("POST", "/v1/chat/completions", secondSecret, "first-request", chat), http.StatusOK)
	if hit := f.lastUpstreamHit(); hit.url != "/v1/chat/completions" || strings.Contains(fmt.Sprint(hit.headers), secondSecret) {
		t.Fatal("unexpected upstream path or platform key forwarded upstream")
	}

	readPage := func(path string) map[string]any {
		t.Helper()
		rec := f.do("GET", path, cookie, "")
		checkStatus(rec, http.StatusOK)
		return dataOf(t, rec)
	}
	usagePath := keys + "/" + keyID + "/usage?limit=1"
	pageOne := readPage(usagePath)
	pageTwo := readPage(usagePath + "&cursor=" + url.QueryEscape(pageOne["nextCursor"].(string)))
	seen := map[string]bool{}
	for _, page := range []map[string]any{pageOne, pageTwo} {
		logs := page["logs"].([]any)
		if len(logs) != 1 {
			t.Fatalf("expected one usage entry per page, got %d", len(logs))
		}
		row := logs[0].(map[string]any)
		seen[row["requestId"].(string)] = true
		if row["credits"] != "0.00005000" || row["inputTokens"] != float64(10) || row["outputTokens"] != float64(20) {
			t.Fatal("usage did not reflect actual upstream tokens")
		}
	}
	if !seen["first-request"] || !seen["second-request"] || pageTwo["nextCursor"] != nil {
		t.Fatal("usage cursor crossed key boundaries or repeated a request")
	}
	rec := f.do("POST", keys+"/"+keyID+"/revoke", cookie, "")
	checkStatus(rec, http.StatusOK)
	checkStatus(f.do("POST", keys+"/"+keyID+"/revoke", cookie, ""), http.StatusOK)
	checkStatus(gatewayRequest("GET", "/v1/models", secret, "", ""), http.StatusUnauthorized)
	checkStatus(gatewayRequest("GET", "/v1/models", secondSecret, "", ""), http.StatusOK)
}

func TestAPIKeyBaseURL(t *testing.T) {
	for _, tc := range []struct{ configured, want string }{
		{"https://gateway.example.test/prefix/", "https://gateway.example.test/prefix/v1"},
		{"https://gateway.example.test/v1", "https://gateway.example.test/v1"},
		{"http://127.0.0.1:8788", "http://127.0.0.1:8788/v1"},
		{"http://gateway.example.test", ""},
		{"https://user:pass@gateway.example.test", ""},
		{"https://gateway.example.test?", ""},
		{"https://gateway.example.test/#query", ""},
	} {
		if got := apiKeyBaseURL(tc.configured); got != tc.want {
			t.Errorf("apiKeyBaseURL(%q) = %q, want %q", tc.configured, got, tc.want)
		}
	}
}

func TestConsoleAPIKeyLimitsCreateAndPatch(t *testing.T) {
	const keys = "/console/api/api-keys"
	f := newAPIEmptyFixture(t)
	ctx := t.Context()
	const password = "local-api-key-fixture"
	hash, err := crypto.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	login := func(email string) string {
		t.Helper()
		if _, err := f.store.CreateUser(ctx, store.UserInput{Email: email, PasswordHash: hash, Role: store.RoleUser}); err != nil {
			t.Fatal(err)
		}
		rec := f.do("POST", "/console/api/auth/login", "", fmt.Sprintf(`{"email":%q,"password":%q}`, email, password))
		if rec.Code != http.StatusOK {
			t.Fatalf("login returned %d", rec.Code)
		}
		return sessionCookie(rec)
	}
	cookie, otherCookie := login("limits-owner@test.local"), login("limits-other@test.local")
	want := func(rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body.String())
		}
	}

	// 非法限制一律 400，且不会创建密钥。
	for _, bad := range []string{
		`{"name":"k","quotaCredits":0}`,
		`{"name":"k","quotaCredits":"abc"}`,
		`{"name":"k","window5hCredits":-1}`,
		`{"name":"k","concurrencyLimit":1.5}`,
		`{"name":"k","concurrencyLimit":1001}`,
		`{"name":"k","ipAllowlist":["not-an-ip"]}`,
		`{"name":"k","ipBlocklist":"1.2.3.4"}`,
		`{"name":"k","allowedModels":[1]}`,
	} {
		want(f.do("POST", keys, cookie, bad), http.StatusBadRequest)
	}
	if n := len(dataOf(t, f.do("GET", keys, cookie, ""))["keys"].([]any)); n != 0 {
		t.Fatalf("失败的创建不应落库，现有 %d 把", n)
	}

	rec := f.do("POST", keys, cookie, `{"name":"限额","quotaCredits":"5","window1dCredits":1.5,"concurrencyLimit":2,`+
		`"ipAllowlist":["203.0.113.9/24","203.0.113.9/24"],"allowedModels":["chat-model"]}`)
	want(rec, http.StatusCreated)
	key := dataOf(t, rec)["key"].(map[string]any)
	limits := key["limits"].(map[string]any)
	allow := limits["ipAllowlist"].([]any)
	if limits["quotaCredits"] != "5.00000000" || limits["window1dCredits"] != "1.50000000" || limits["window5hCredits"] != nil ||
		limits["concurrencyLimit"] != float64(2) || len(allow) != 1 || allow[0] != "203.0.113.0/24" {
		t.Fatalf("创建返回的限制不符: %v", limits)
	}
	keyID := key["id"].(string)

	// PATCH 只改出现的字段，缺省保持原值，null 清除。
	want(f.do("PATCH", keys+"/"+keyID+"/limits", otherCookie, `{"quotaCredits":9}`), http.StatusNotFound)
	want(f.do("PATCH", keys+"/"+keyID+"/limits", cookie, `{"name":"x"}`), http.StatusBadRequest)
	want(f.do("PATCH", keys+"/"+keyID+"/limits", cookie, `{"quotaCredits":0}`), http.StatusBadRequest)
	rec = f.do("PATCH", keys+"/"+keyID+"/limits", cookie, `{"quotaCredits":null,"concurrencyLimit":7}`)
	want(rec, http.StatusOK)
	limits = dataOf(t, rec)["limits"].(map[string]any)
	if limits["quotaCredits"] != nil || limits["concurrencyLimit"] != float64(7) || limits["window1dCredits"] != "1.50000000" ||
		len(limits["allowedModels"].([]any)) != 1 {
		t.Fatalf("PATCH 合并语义错误: %v", limits)
	}

	// 吊销后不可再编辑。
	want(f.do("POST", keys+"/"+keyID+"/revoke", cookie, ""), http.StatusOK)
	want(f.do("PATCH", keys+"/"+keyID+"/limits", cookie, `{"concurrencyLimit":1}`), http.StatusNotFound)
}
