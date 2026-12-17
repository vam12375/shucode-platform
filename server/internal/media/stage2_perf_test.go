package media

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTerminalSavedProjectRemovedFromLiveQueue(t *testing.T) {
	now := time.Now()
	terminal := Project{
		ID:     uuid.NewString(),
		TeamID: uuid.NewString(),
		Status: "completed",
		Canvas: &CanvasRequest{},
		Shots:  []Shot{{Status: "succeeded", OutputAssetID: "a1"}},
		TeamAssetArchives: []CanvasTeamAssetArchive{
			{SourceAssetID: "a1", TeamAssetID: "t1", Status: "saved", Explicit: true},
		},
	}
	if next := nextArchiveCheck(terminal, now); !next.IsZero() {
		t.Fatalf("terminal saved project must be removed from live queue, got next=%v", next)
	}
	active := terminal
	active.Status = "running"
	if next := nextArchiveCheck(active, now); next.IsZero() || !next.After(now) {
		t.Fatalf("active project with saved archive should retain delayed recheck, got next=%v", next)
	}
}

func TestWorkerGenerationBackoffAppliesImmediatelyWithoutExtraTick(t *testing.T) {
	ctx := t.Context()
	f, p := newToAPIsImageFixture(t, 0)
	f.s.Tick(ctx)
	f.queryCode.Store(429)
	forceImageQueryDue(t, f, p)
	// 本次 Tick 写回 ImageNextQueryAt 并释放租约后，应按最新 version 立刻生效退避，不再白跑额外一轮。
	f.s.Tick(ctx)
	p = current(t, f.fixture, p)
	due := p.Shots[0].ImageNextQueryAt
	if time.Until(due) < 25*time.Second {
		t.Fatalf("expected >=25s backoff, got %v", time.Until(due))
	}
	checks, err := f.s.Repo.Store.ListDueMediaProjectChecks(ctx, due.Add(-time.Second), 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 0 {
		t.Fatalf("backoff did not persist immediately after lease release; still due: %+v", checks)
	}
	checksAtDue, err := f.s.Repo.Store.ListDueMediaProjectChecks(ctx, due, 32)
	if err != nil || len(checksAtDue) != 1 || checksAtDue[0].Key != ProjectKey(p.TeamID, p.ID) {
		t.Fatalf("expected project due at %v, got %+v err=%v", due, checksAtDue, err)
	}
}

func TestMediaWorkerPoolsIsolateComposeAndIOPools(t *testing.T) {
	pools := newMediaWorkerPools()
	composeBlocked := make(chan struct{})
	composeStarted := make(chan struct{}, mediaComposeWorkerConcurrency)
	for i := 0; i < mediaComposeWorkerConcurrency; i++ {
		key := "media:project:t:compose-" + string(rune('a'+i))
		if !pools.dispatch(pools.compose, key, func() {
			composeStarted <- struct{}{}
			<-composeBlocked
		}) {
			t.Fatalf("expected compose slot %d available", i)
		}
	}
	for i := 0; i < mediaComposeWorkerConcurrency; i++ {
		<-composeStarted
	}
	// 合成池已满时，新增合成任务返回 false（退回队尾），但 IO 池完全不受阻塞。
	if pools.dispatch(pools.compose, "media:project:t:compose-extra", func() {}) {
		t.Fatal("expected full compose pool to reject extra compose task")
	}
	ioDone := make(chan struct{})
	if !pools.dispatch(pools.io, "media:project:t:io-fast", func() { close(ioDone) }) {
		t.Fatal("expected IO pool to remain unblocked while compose pool is saturated")
	}
	select {
	case <-ioDone:
	case <-time.After(time.Second):
		t.Fatal("IO task blocked by compose pool")
	}
	// 同一个 key 正在执行时应去重，不会重复派发第二个协程。
	var mu sync.Mutex
	dupRan := false
	if !pools.dispatch(pools.compose, "media:project:t:compose-a", func() {
		mu.Lock()
		dupRan = true
		mu.Unlock()
	}) {
		t.Fatal("duplicate inflight key should be absorbed cleanly")
	}
	close(composeBlocked)
	pools.Wait()
	mu.Lock()
	if dupRan {
		t.Fatal("duplicate inflight key should not have launched concurrently")
	}
	mu.Unlock()

	// 验证 ScheduleMediaProjectCheckForVersion 忽略过期 version。
	ctx := t.Context()
	mem, err := store.NewMemoryStore(ctx, store.MemoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Dispose(ctx)
	key := "media:project:team:vcheck"
	if err := mem.SetConfigValue(ctx, key, []byte(`{"version":2}`)); err != nil {
		t.Fatal(err)
	}
	if err := mem.ScheduleMediaProjectCheckForVersion(ctx, key, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	rows, err := mem.ListDueMediaProjectChecks(ctx, time.Now().Add(time.Second), 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("stale version should not delete check: rows=%+v err=%v", rows, err)
	}
	if err := mem.ScheduleMediaProjectCheckForVersion(ctx, key, 2, time.Time{}); err != nil {
		t.Fatal(err)
	}
	rows, err = mem.ListDueMediaProjectChecks(ctx, time.Now().Add(time.Second), 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("matching version should remove check: rows=%+v err=%v", rows, err)
	}
}

func TestReferenceFFmpegSemaphoreRespectsContextCancellation(t *testing.T) {
	// 占满全部信号量槽位，验证已取消上下文能立刻返回 source_import_cancelled。
	releases := make([]func(), 0, cap(referenceFFmpegSlots))
	for i := 0; i < cap(referenceFFmpegSlots); i++ {
		rel, err := acquireReferenceFFmpegSlot(t.Context())
		if err != nil {
			t.Fatalf("acquire slot %d: %v", i, err)
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			rel()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := acquireReferenceFFmpegSlot(ctx); err == nil || err.Error() != "source_import_cancelled" {
		t.Fatalf("expected source_import_cancelled when saturated, got %v", err)
	}
}
