package events

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func receive(t *testing.T, ch <-chan []string, within time.Duration) []string {
	t.Helper()
	select {
	case domains := <-ch:
		return domains
	case <-time.After(within):
		t.Fatal("等待事件超时")
		return nil
	}
}

func assertDomains(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("domains 不符: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("domains 不符: got %v want %v", got, want)
		}
	}
}

func TestInProcCoalescesDomains(t *testing.T) {
	bus := NewInProc()
	defer bus.Close()
	ch, cancel := bus.Subscribe(context.Background())
	defer cancel()
	bus.Emit(DomainTeams)
	bus.Emit(DomainModels, DomainTeams)
	bus.Emit(DomainProviders)
	// 300ms 合并窗口:一次推送、并集、有序。
	assertDomains(t, receive(t, ch, time.Second), DomainModels, DomainProviders, DomainTeams)
	select {
	case extra := <-ch:
		t.Fatalf("合并窗口只应推送一次: %v", extra)
	case <-time.After(400 * time.Millisecond):
	}
}

func TestInProcUnsubscribe(t *testing.T) {
	bus := NewInProc()
	ch, cancel := bus.Subscribe(context.Background())
	cancel()
	bus.Emit(DomainTeams)
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("取消订阅后不应再收到事件")
		}
	case <-time.After(500 * time.Millisecond):
		// 通道关闭或事件被丢弃都可以接受;关键是没向已关闭通道发送导致 panic。
	}
	bus.Close()
}

func TestInProcSubscribeWithCanceledContext(t *testing.T) {
	bus := NewInProc()
	defer bus.Close()
	ctx, cancelContext := context.WithCancel(t.Context())
	cancelContext()
	for range 20 {
		ch, cancel := bus.Subscribe(ctx)
		select {
		case _, ok := <-ch:
			if ok {
				t.Fatal("上下文取消后订阅通道应关闭")
			}
		case <-time.After(time.Second):
			t.Fatal("等待订阅通道关闭超时")
		}
		cancel()
	}
}

func TestSnapshotReloadsWhenInvalidatedDuringFirstLoad(t *testing.T) {
	var snapshot Snapshot[int]
	var calls atomic.Int32
	loading := make(chan struct{})
	resume := make(chan struct{})
	result := make(chan int, 1)
	go func() {
		value, err := snapshot.Get(t.Context(), time.Now, time.Minute, time.Second, func(ctx context.Context) (int, error) {
			if calls.Add(1) == 1 {
				close(loading)
				select {
				case <-resume:
					return 1, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			}
			return 2, nil
		})
		if err != nil {
			t.Error(err)
		}
		result <- value
	}()
	select {
	case <-loading:
	case <-time.After(time.Second):
		t.Fatal("等待首次快照加载超时")
	}
	snapshot.Invalidate()
	close(resume)
	if got := <-result; got != 2 {
		t.Fatalf("失效后的快照应重新加载，实际返回 %d", got)
	}
	if got, err := snapshot.Get(t.Context(), time.Now, time.Minute, time.Second, func(context.Context) (int, error) {
		return 3, nil
	}); err != nil || got != 2 {
		t.Fatalf("后续读取应命中新快照，实际返回 %d, %v", got, err)
	}
}

func TestRedisBusFanout(t *testing.T) {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("未设置 TEST_REDIS_URL,跳过 Redis 总线测试")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	opts.DB = 15
	clientA := redis.NewClient(opts)
	clientB := redis.NewClient(opts)
	defer clientA.Close()
	defer clientB.Close()
	ctx := context.Background()
	busA, err := NewRedis(ctx, clientA)
	if err != nil {
		t.Fatal(err)
	}
	busB, err := NewRedis(ctx, clientB)
	if err != nil {
		t.Fatal(err)
	}
	defer busA.Close()
	defer busB.Close()
	chA, cancelA := busA.Subscribe(ctx)
	defer cancelA()
	chB, cancelB := busB.Subscribe(ctx)
	defer cancelB()

	busA.Emit(DomainReleases, DomainDevices)
	assertDomains(t, receive(t, chA, 2*time.Second), DomainDevices, DomainReleases)
	assertDomains(t, receive(t, chB, 2*time.Second), DomainDevices, DomainReleases)
}
