package gwapp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type countingGatewayStore struct {
	store.PlatformStore
	listModelsCalls  atomic.Int64
	listRoutesCalls  atomic.Int64
	listProvCalls    atomic.Int64
	getPricingCalls  atomic.Int64
	getPolicyCalls   atomic.Int64
	touchDeviceCalls atomic.Int64
}

func (s *countingGatewayStore) ListModels(ctx context.Context, includeDisabled bool) ([]store.PlatformModelRecord, error) {
	s.listModelsCalls.Add(1)
	time.Sleep(15 * time.Millisecond)
	return s.PlatformStore.ListModels(ctx, includeDisabled)
}

func (s *countingGatewayStore) ListUpstreamRoutes(ctx context.Context, modelID string, includeDisabled bool) ([]store.UpstreamRouteRecord, error) {
	s.listRoutesCalls.Add(1)
	return s.PlatformStore.ListUpstreamRoutes(ctx, modelID, includeDisabled)
}

func (s *countingGatewayStore) ListUpstreamProviders(ctx context.Context, includeDisabled bool) ([]store.UpstreamProviderRecord, error) {
	s.listProvCalls.Add(1)
	return s.PlatformStore.ListUpstreamProviders(ctx, includeDisabled)
}

func (s *countingGatewayStore) GetModelPricing(ctx context.Context) (*store.PricingDocSnapshot, error) {
	s.getPricingCalls.Add(1)
	return s.PlatformStore.GetModelPricing(ctx)
}

func (s *countingGatewayStore) GetTeamPolicy(ctx context.Context, teamID string) (*store.TeamPolicyRecord, error) {
	s.getPolicyCalls.Add(1)
	return s.PlatformStore.GetTeamPolicy(ctx, teamID)
}

func (s *countingGatewayStore) TouchDeviceToken(ctx context.Context, id string, at time.Time) error {
	s.touchDeviceCalls.Add(1)
	return s.PlatformStore.TouchDeviceToken(ctx, id, at)
}

func TestGatewayConfigCacheSingleflightAndEventInvalidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mem, err := store.NewMemoryStore(ctx, store.MemoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Dispose(ctx)
	if _, err := mem.UpsertModel(ctx, store.UpsertModelInput{
		ModelID: "m-cache", DisplayName: "Cache Model", UpstreamModel: "m-cache",
		InputPricePerMtok: "1", OutputPricePerMtok: "1",
	}); err != nil {
		t.Fatal(err)
	}
	team, err := mem.CreateTeam(ctx, store.CreateTeamInput{Name: "t-cache", QuotaCredits: "10.00000000"})
	if err != nil {
		t.Fatal(err)
	}
	counted := &countingGatewayStore{PlatformStore: mem}
	bus := events.NewInProc()
	defer bus.Close()

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	cache := NewGatewayConfigCache(ctx, counted, &Env{}, nil, bus, 30*time.Second, func() time.Time { return now })
	defer cache.Close()

	// 1. 并发冷加载必须通过 singleflight 合并为 1 次后端查询。
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := cache.GetModel(ctx, "m-cache")
			if err != nil || m == nil || m.DisplayName != "Cache Model" {
				t.Errorf("GetModel failed: %+v %v", m, err)
			}
		}()
	}
	wg.Wait()
	if got := counted.listModelsCalls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight ListModels call, got %d", got)
	}

	// 2. 命中缓存不应再次查询存储。
	if _, err := cache.GetModel(ctx, "m-cache"); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.GetModelPricing(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.GetModelPricing(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.GetTeamPolicy(ctx, team.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.GetTeamPolicy(ctx, team.ID); err != nil {
		t.Fatal(err)
	}
	if counted.listModelsCalls.Load() != 1 || counted.getPricingCalls.Load() != 1 || counted.getPolicyCalls.Load() != 1 {
		t.Fatalf("cache miss on hot reads: models=%d pricing=%d policy=%d",
			counted.listModelsCalls.Load(), counted.getPricingCalls.Load(), counted.getPolicyCalls.Load())
	}

	// 3. events.Bus 域变更事件应主动失效对应缓存。
	if _, err := mem.UpsertModel(ctx, store.UpsertModelInput{
		ModelID: "m-cache", DisplayName: "Cache Model v2", UpstreamModel: "m-cache",
		InputPricePerMtok: "1", OutputPricePerMtok: "1",
	}); err != nil {
		t.Fatal(err)
	}
	bus.Emit(events.DomainModels, events.DomainPlatformConfig, events.DomainTeams)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m, err := cache.GetModel(ctx, "m-cache")
		if err == nil && m != nil && m.DisplayName == "Cache Model v2" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	m, err := cache.GetModel(ctx, "m-cache")
	if err != nil || m == nil || m.DisplayName != "Cache Model v2" {
		t.Fatalf("expected event-driven cache invalidation: got %+v err=%v", m, err)
	}

	// 4. TouchDeviceToken 60s 进程内节流。
	if !cache.ShouldTouchDevice("dev-1", nil, now) {
		t.Fatal("first device touch should proceed")
	}
	if cache.ShouldTouchDevice("dev-1", nil, now.Add(30*time.Second)) {
		t.Fatal("touch within 60s should be throttled")
	}
	if !cache.ShouldTouchDevice("dev-1", nil, now.Add(60*time.Second)) {
		t.Fatal("touch at 60s should proceed")
	}
}

func TestSinglePassSSEFastPathAndPrivacy(t *testing.T) {
	frames := strings.Join([]string{
		`data: {"id":"c1","choices":[{"delta":{"content":"hello "}}]}`,
		`data: {"id":"c2","choices":[{"delta":{"content":"world"}}]}`,
		`data: {"id":"c3","choices":[],"usage":{"prompt_tokens":120,"completion_tokens":30,"prompt_tokens_details":{"cached_tokens":20}}}`,
		`event: error` + "\n" + `data: {"type":"error","error":{"message":"ToAPIs secret-provider-url"}}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"

	for _, step := range []int{1, 7, 31, len(frames)} {
		scanner := NewOpenAIScanner()
		filter := &providerEventFilter{}
		var out []byte
		for pos := 0; pos < len(frames); pos += step {
			end := min(pos+step, len(frames))
			visible, err := filter.pushWithScanner([]byte(frames[pos:end]), scanner)
			if err != nil {
				t.Fatalf("step %d err: %v", step, err)
			}
			out = append(out, visible...)
		}
		if !scanner.UsageComplete() || scanner.Usage() != (UsageCounts{InputTokens: 100, OutputTokens: 30, CacheReadTokens: 20}) {
			t.Fatalf("step %d usage mismatch: complete=%v usage=%+v", step, scanner.UsageComplete(), scanner.Usage())
		}
		text := string(out)
		if strings.Contains(text, "ToAPIs") || strings.Contains(text, "secret-provider-url") {
			t.Fatalf("step %d leaked error detail: %s", step, text)
		}
		if !strings.Contains(text, "hello ") || !strings.Contains(text, publicProviderFailure) || !strings.Contains(text, "[DONE]") {
			t.Fatalf("step %d missing expected stream content: %s", step, text)
		}
	}
}

func TestRawMessagePassthroughPreservesLargePayloadAndRewritesFields(t *testing.T) {
	f := newGatewayFixture(t, nil)
	f.handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat-1","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}
	blob := strings.Repeat("QUFB", 4096)
	reqBody := `{"model":"claude-sonnet-4-5","max_tokens":500000,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + blob + `"}}]}]}`
	rec := f.do("POST", "/v1/chat/completions", f.token, reqBody)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var forwarded map[string]any
	if err := json.Unmarshal(f.lastBody, &forwarded); err != nil {
		t.Fatal(err)
	}
	if forwarded["max_tokens"] != float64(maxMaxTokens) {
		t.Fatalf("expected clamped max_tokens=%d, got %v", maxMaxTokens, forwarded["max_tokens"])
	}
	if !strings.Contains(string(f.lastBody), blob) {
		t.Fatal("expected large base64 payload preserved verbatim")
	}
}
