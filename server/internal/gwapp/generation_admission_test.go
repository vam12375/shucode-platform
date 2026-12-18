package gwapp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/vam12375/shucode-platform/server/internal/ratelimit"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type admissionStore struct {
	store.PlatformStore
	calls atomic.Int32
}

func (s *admissionStore) AdmitUsage(ctx context.Context, in store.ReserveQuotaInput) (store.ReserveResult, error) {
	s.calls.Add(1)
	return s.PlatformStore.AdmitUsage(ctx, in)
}

func guardedGateway(t *testing.T, queue int, wait time.Duration) (*gatewayFixture, *Admission, *admissionStore) {
	t.Helper()
	f := newGatewayFixture(t, nil)
	st := &admissionStore{PlatformStore: f.store}
	limiter := ratelimit.NewGatewayLimiter(nil)
	t.Cleanup(limiter.Close)
	gate := NewAdmission(limiter, 1, queue, wait)
	t.Cleanup(gate.Close)
	f.engine = New(Deps{
		Store: st, Env: f.env, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
		HTTPClient: f.upstream.Client(), Admission: gate, RateLimiter: limiter,
	})
	f.setHandler(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, openAISuccessBody) })
	return f, gate, st
}

const guardedBody = `{"model":"claude-sonnet-4-5"}`

func TestGatewayPressurePrecedesUsage(t *testing.T) {
	f, gate, st := guardedGateway(t, 0, time.Second)
	gate.updatePressure(true, 0)
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses", deepSeekSearchPath, deepSeekFetchPath} {
		rec := f.do("POST", path, f.token, guardedBody)
		if rec.Code != 429 || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "rate_limit_error") {
			t.Fatalf("%s 未按限流协议响应: %d", path, rec.Code)
		}
	}
	if f.do("POST", "/v1/messages", "", guardedBody).Code != 401 || f.do("GET", "/healthz", "", "").Code != 200 || f.do("GET", "/v1/models", f.token, "").Code != 200 {
		t.Fatal("过载时仍应鉴权并保留健康及目录查询")
	}
	if req, _ := f.upstreamRequest(); req != nil || st.calls.Load() != 0 || len(f.usageRecords()) != 0 {
		t.Fatal("过载请求不应触达上游或参与结算")
	}
	gate.updatePressure(false, 0)
	if rec := f.do("POST", "/v1/chat/completions", f.token, guardedBody); rec.Code != 200 || st.calls.Load() != 1 || len(f.usageRecords()) != 1 {
		t.Fatalf("压力解除应仅处理新请求: %d", rec.Code)
	}
}

func waitGatewayQueue(t *testing.T, gate *Admission, n int) {
	t.Helper()
	until := time.Now().Add(2 * time.Second)
	for {
		if _, q, _, _ := gate.Stats(); q == n {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("waiting for %d queued", n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGatewayQueueRechecksRevocationAndTimeout(t *testing.T) {
	f, gate, st := guardedGateway(t, 1, 2*time.Second)
	gate.updatePressure(true, 0)
	status := make(chan int, 1)
	go func() { status <- f.do("POST", "/v1/chat/completions", f.token, guardedBody).Code }()
	waitGatewayQueue(t, gate, 1)
	if _, err := f.store.RevokeDeviceTokensForUser(t.Context(), f.userID, time.Now()); err != nil {
		t.Fatal(err)
	}
	gate.updatePressure(false, 0)
	if code := <-status; code != 401 || st.calls.Load() != 0 {
		t.Fatalf("吊销后不应放行: %d", code)
	}
	if active, q, _, _ := gate.Stats(); active != 0 || q != 0 {
		t.Fatal("重验失败泄漏并发槽")
	}

	f, gate, st = guardedGateway(t, 1, 10*time.Millisecond)
	gate.updatePressure(true, 0)
	rec := f.do("POST", "/v1/responses", f.token, guardedBody)
	if _, q, _, expired := gate.Stats(); rec.Code != 429 || q != 0 || expired != 1 || st.calls.Load() != 0 {
		t.Fatal("超时应在上游提交前拒绝")
	}
}

func TestGatewayQueueDisconnect(t *testing.T) {
	f, gate, st := guardedGateway(t, 1, 10*time.Second)
	gate.updatePressure(true, 0)
	server := httptest.NewServer(f.engine)
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/chat/completions", strings.NewReader(guardedBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, _ := server.Client().Do(req); resp != nil {
			resp.Body.Close()
		}
	}()
	waitGatewayQueue(t, gate, 1)
	cancel()
	<-done
	waitGatewayQueue(t, gate, 0)
	if st.calls.Load() != 0 {
		t.Fatal("断连后不能调用额度准入")
	}
}

func TestGatewayAdmissionChunkedBody(t *testing.T) {
	f, gate, st := guardedGateway(t, 1, time.Second)
	for _, size := range []int{20, 128 << 10} {
		body := `{"model":"claude-sonnet-4-5","input":"` + strings.Repeat("x", size) + `"}`
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.ContentLength = -1
		req.Header.Set("Authorization", "Bearer "+f.token)
		rec := httptest.NewRecorder()
		f.engine.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("chunked size=%d status=%d", size, rec.Code)
		}
		if _, sent := f.upstreamRequest(); !strings.Contains(string(sent), strings.Repeat("x", size)) {
			t.Fatal("分块正文被截断")
		}
	}
	if active, q, _, _ := gate.Stats(); active != 0 || q != 0 || st.calls.Load() != 2 {
		t.Fatal("请求结束未全部释放")
	}
}

func TestGatewayGlobalLimiterFailureStopsBeforeBilling(t *testing.T) {
	f := newGatewayFixture(t, nil)
	st := &admissionStore{PlatformStore: f.store}
	limiter := ratelimit.NewGatewayLimiter(&admissionRedisStub{eval: func(context.Context, []string, ...any) *redis.Cmd {
		return redis.NewCmdResult(nil, errors.New("shared limiter unavailable"))
	}})
	defer limiter.Close()
	gate := NewAdmission(limiter, 1, 1, time.Second)
	defer gate.Close()
	f.engine = New(Deps{
		Store: st, Env: f.env, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
		HTTPClient: f.upstream.Client(), Admission: gate, RateLimiter: limiter,
	})
	rec := f.do("POST", "/v1/chat/completions", f.token, guardedBody)
	if req, _ := f.upstreamRequest(); req != nil || st.calls.Load() != 0 || rec.Code != 503 || rec.Header().Get("Retry-After") == "" || strings.Contains(rec.Body.String(), "shared limiter") {
		t.Fatalf("无法取得全局槽时应拒绝新请求: %d", rec.Code)
	}
}
