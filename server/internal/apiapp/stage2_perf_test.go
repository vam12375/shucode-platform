package apiapp

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type stage2CountingStore struct {
	store.PlatformStore
	listModelsCalls    atomic.Int64
	opsOverviewCalls   atomic.Int64
	listQuotaCalls     atomic.Int64
	pendingQuotaCalls  atomic.Int64
	getProviderCalls   atomic.Int64
	listProvidersCalls atomic.Int64
	getRouteCalls      atomic.Int64
	getActiveRelCalls  atomic.Int64
}

func (s *stage2CountingStore) ListModels(ctx context.Context, includeDisabled bool) ([]store.PlatformModelRecord, error) {
	s.listModelsCalls.Add(1)
	time.Sleep(10 * time.Millisecond)
	return s.PlatformStore.ListModels(ctx, includeDisabled)
}

func (s *stage2CountingStore) OpsOverview(ctx context.Context, since time.Time) (*store.OpsOverview, error) {
	s.opsOverviewCalls.Add(1)
	time.Sleep(10 * time.Millisecond)
	return s.PlatformStore.OpsOverview(ctx, since)
}

func (s *stage2CountingStore) ListQuotaRequests(ctx context.Context, teamID string) ([]store.QuotaRequestRecord, error) {
	s.listQuotaCalls.Add(1)
	return s.PlatformStore.ListQuotaRequests(ctx, teamID)
}

func (s *stage2CountingStore) ListPendingQuotaRequests(ctx context.Context, limit int64) ([]store.QuotaRequestRecord, error) {
	s.pendingQuotaCalls.Add(1)
	return s.PlatformStore.ListPendingQuotaRequests(ctx, limit)
}

func (s *stage2CountingStore) GetUpstreamProvider(ctx context.Context, id string) (*store.UpstreamProviderRecord, error) {
	s.getProviderCalls.Add(1)
	return s.PlatformStore.GetUpstreamProvider(ctx, id)
}

func (s *stage2CountingStore) ListUpstreamProviders(ctx context.Context, includeDisabled bool) ([]store.UpstreamProviderRecord, error) {
	s.listProvidersCalls.Add(1)
	return s.PlatformStore.ListUpstreamProviders(ctx, includeDisabled)
}

func (s *stage2CountingStore) GetUpstreamRoute(ctx context.Context, id string) (*store.UpstreamRouteRecord, error) {
	s.getRouteCalls.Add(1)
	return s.PlatformStore.GetUpstreamRoute(ctx, id)
}

func (s *stage2CountingStore) GetActiveRelease(ctx context.Context) (*store.ReleaseRecord, error) {
	s.getActiveRelCalls.Add(1)
	return s.PlatformStore.GetActiveRelease(ctx)
}

func TestStage2APICacheSingleflightAndDashboard(t *testing.T) {
	f := newAPIFixture(t)
	counted := &stage2CountingStore{PlatformStore: f.store}
	f.deps.Store = counted
	bus := events.NewInProc()
	defer bus.Close()
	f.deps.ConfigEvents = bus
	cache := NewAPICache(t.Context(), bus, 15*time.Second, 15*time.Second, f.deps.Now)
	defer cache.Close()
	f.deps.Cache = cache

	cookie := f.loginAdmin()

	// 1. 并发请求 /console/api/ops/dashboard?period=30d 应通过 singleflight 合并并走 ListPendingQuotaRequests。
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := f.do(http.MethodGet, "/console/api/ops/dashboard?period=30d", cookie, "")
			if rec.Code != 200 {
				t.Errorf("dashboard status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	// 单次大盘构造调用 2 次 OpsOverview（24h + 1h），6 并发不应放大到 12 次。
	if got := counted.opsOverviewCalls.Load(); got != 2 {
		t.Fatalf("expected 2 OpsOverview calls across 6 concurrent dashboard requests, got %d", got)
	}
	if counted.listQuotaCalls.Load() != 0 || counted.pendingQuotaCalls.Load() != 1 {
		t.Fatalf("expected ListPendingQuotaRequests=1 and ListQuotaRequests=0, got pending=%d all=%d",
			counted.pendingQuotaCalls.Load(), counted.listQuotaCalls.Load())
	}

	// 2. 并发冷加载 GetUserConfigCatalog 合并为 1 次 ListModels，并在 DomainModels 事件后失效。
	counted.listModelsCalls.Store(0)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := cache.GetUserConfigCatalog(t.Context(), f.deps); err != nil {
				t.Errorf("GetUserConfigCatalog: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := counted.listModelsCalls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight ListModels call, got %d", got)
	}
	bus.Emit(events.DomainModels)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := cache.GetUserConfigCatalog(t.Context(), f.deps); err != nil {
			t.Fatal(err)
		}
		if counted.listModelsCalls.Load() == 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if counted.listModelsCalls.Load() != 2 {
		t.Fatal("expected DomainModels event to invalidate user-config catalog cache")
	}
}

func TestStage2PasswordKDFGateCoversProfileAndUsers(t *testing.T) {
	f := newAPIFixture(t)
	cookie := f.loginAdmin()

	// 占满容量为 1 的全局 PasswordKDFGate，验证 PATCH /profile 与 POST /users 均返回 429 + Retry-After: 1。
	gate := NewPasswordKDFGate(1)
	if !gate.TryAcquire() {
		t.Fatal("expected to acquire sole KDF slot")
	}
	defer gate.Release()
	f.deps.PasswordKDFGate = gate
	f.deps.LoginGate = gate

	rec := f.do(http.MethodPatch, "/console/api/profile", cookie, `{"currentPassword":"mendao-admin","password":"NewRootPass123456!"}`)
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("PATCH /profile bypassed PasswordKDFGate: status=%d retryAfter=%q body=%s",
			rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}

	rec = f.do(http.MethodPost, "/console/api/users", cookie, `{"email":"blocked@test.local","displayName":"B","password":"UserPass12345!"}`)
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("POST /users bypassed PasswordKDFGate: status=%d retryAfter=%q body=%s",
			rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
}

func TestStage2RouteProtocolValidationAvoidsNPlusOne(t *testing.T) {
	f := newAPIFixture(t)
	ctx := t.Context()
	p1, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
		Name: "p1", BaseURL: "https://p1.example.test", Protocol: store.ProtocolOpenAIChatCompletions,
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
		Name: "p2", BaseURL: "https://p2.example.test", Protocol: store.ProtocolOpenAIChatCompletions,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, mid := range []string{"m-a", "m-b", "m-c"} {
		if _, err := f.store.UpsertModel(ctx, store.UpsertModelInput{
			ModelID: mid, DisplayName: mid, UpstreamModel: mid,
			InputPricePerMtok: "1", OutputPricePerMtok: "1",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.CreateUpstreamRoute(ctx, store.CreateUpstreamRouteInput{
			ModelID: mid, ProviderID: p1.ID, UpstreamModel: mid, Priority: 1, Weight: 10, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.CreateUpstreamRoute(ctx, store.CreateUpstreamRouteInput{
			ModelID: mid, ProviderID: p2.ID, UpstreamModel: mid, Priority: 2, Weight: 10, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}

	counted := &stage2CountingStore{PlatformStore: f.store}
	f.deps.Store = counted
	if err := validateProviderRouteProtocolMutation(ctx, f.deps, p1.ID, store.ProtocolAnthropicMessages); err == nil {
		t.Fatal("expected protocol conflict when changing shared provider protocol")
	}
	if counted.getProviderCalls.Load() != 0 || counted.listProvidersCalls.Load() != 1 {
		t.Fatalf("expected 0 GetUpstreamProvider and 1 ListUpstreamProviders, got single=%d batch=%d",
			counted.getProviderCalls.Load(), counted.listProvidersCalls.Load())
	}
}
