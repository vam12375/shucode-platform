package gwapp

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/vam12375/shucode-platform/server/internal/ratelimit"
)

type admissionOutcome struct {
	release func()
	waited  bool
	err     error
}

func enterAdmission(a *Admission, ctx context.Context) <-chan admissionOutcome {
	result := make(chan admissionOutcome, 1)
	go func() {
		free, waited, err := a.AcquireWithWait(ctx)
		result <- admissionOutcome{free, waited, err}
	}()
	synctest.Wait()
	return result
}

func checkAdmission(t *testing.T, result <-chan admissionOutcome, waited bool, err error) func() {
	t.Helper()
	synctest.Wait()
	select {
	case got := <-result:
		if got.err != err || got.waited != waited || (got.release == nil) != (err != nil) {
			t.Fatalf("admission: release=%t waited=%t err=%v, want waited=%t err=%v", got.release != nil, got.waited, got.err, waited, err)
		}
		return got.release
	default:
		t.Fatal("admission is still waiting")
		return nil
	}
}

func checkAdmissionStats(t *testing.T, a *Admission, active, queued int, rejected, timedOut uint64) {
	t.Helper()
	synctest.Wait()
	n, q, r, d := a.Stats()
	if n != active || q != queued || r != rejected || d != timedOut {
		t.Fatalf("active, queued, rejected, timedOut = %d %d %d %d, want %d %d %d %d", n, q, r, d, active, queued, rejected, timedOut)
	}
}

func TestAdmissionFIFOAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := NewAdmission(nil, 1, 3, time.Second)
		defer a.Close()
		ctx := t.Context()
		first := checkAdmission(t, enterAdmission(a, ctx), false, nil)
		second := enterAdmission(a, ctx)
		cancelCtx, cancel := context.WithCancel(ctx)
		third := enterAdmission(a, cancelCtx)
		fourth := enterAdmission(a, ctx)
		checkAdmission(t, enterAdmission(a, ctx), false, ErrQueueFull)
		checkAdmissionStats(t, a, 1, 3, 1, 0)
		cancel()
		checkAdmission(t, third, true, context.Canceled)
		checkAdmission(t, enterAdmission(a, cancelCtx), false, context.Canceled)
		checkAdmissionStats(t, a, 1, 2, 1, 0)
		first()
		free := checkAdmission(t, second, true, nil)
		first()
		checkAdmissionStats(t, a, 1, 1, 1, 0)
		free()
		checkAdmission(t, fourth, true, nil)()
		checkAdmissionStats(t, a, 0, 0, 1, 0)
	})
}

func TestAdmissionNoQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := NewAdmission(nil, 1, 0, time.Second)
		defer a.Close()
		ctx := t.Context()
		free := checkAdmission(t, enterAdmission(a, ctx), false, nil)
		checkAdmission(t, enterAdmission(a, ctx), false, ErrQueueFull)
		free()
		a.updatePressure(true, 0)
		checkAdmission(t, enterAdmission(a, ctx), false, ErrQueueFull)
		a.updatePressure(false, 0)
		checkAdmission(t, enterAdmission(a, ctx), false, nil)()
		checkAdmissionStats(t, a, 0, 0, 2, 0)
	})
}

func TestAdmissionTimeoutAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := NewAdmission(nil, 1, 2, time.Second)
		defer a.Close()
		ctx := t.Context()
		free := checkAdmission(t, enterAdmission(a, ctx), false, nil)
		shortCtx, cancel := context.WithTimeout(ctx, time.Millisecond)
		defer cancel()
		short := enterAdmission(a, shortCtx)
		long := enterAdmission(a, ctx)
		time.Sleep(time.Millisecond)
		checkAdmission(t, short, true, context.DeadlineExceeded)
		checkAdmissionStats(t, a, 1, 1, 0, 0)
		time.Sleep(time.Second)
		checkAdmission(t, long, true, ErrQueueTimeout)
		queued := enterAdmission(a, ctx)
		a.Close()
		checkAdmission(t, queued, true, ErrAdmissionClosed)
		checkAdmission(t, enterAdmission(a, ctx), false, ErrAdmissionClosed)
		checkAdmissionStats(t, a, 1, 0, 0, 1)
		free()
		checkAdmissionStats(t, a, 0, 0, 0, 1)
	})
}

func TestAdmissionPressureRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := NewAdmission(nil, 7, 7, time.Second)
		defer a.Close()
		a.updatePressure(true, 0)
		var queued [7]<-chan admissionOutcome
		for i := range queued {
			queued[i] = enterAdmission(a, t.Context())
		}
		checkAdmissionStats(t, a, 0, 7, 0, 0)
		a.updatePressure(false, 0)
		checkAdmissionStats(t, a, 3, 4, 0, 0)
		a.updatePressure(false, 0)
		time.Sleep(49 * time.Millisecond)
		checkAdmissionStats(t, a, 3, 4, 0, 0)
		time.Sleep(time.Millisecond)
		checkAdmissionStats(t, a, 6, 1, 0, 0)
		time.Sleep(50 * time.Millisecond)
		checkAdmissionStats(t, a, 7, 0, 0, 0)
		var next [7]<-chan admissionOutcome
		for i := range next {
			next[i] = enterAdmission(a, t.Context())
		}
		for _, w := range queued {
			checkAdmission(t, w, true, nil)()
		}
		// 普通满槽后积压没有带宽压力，全部可在同一时刻放行。
		checkAdmissionStats(t, a, 7, 0, 0, 0)
		for _, w := range next {
			checkAdmission(t, w, true, nil)()
		}
		checkAdmissionStats(t, a, 0, 0, 0, 0)
	})
}

type admissionRedisStub struct {
	redis.UniversalClient
	eval func(context.Context, []string, ...any) *redis.Cmd
}

func (r *admissionRedisStub) EvalSha(ctx context.Context, _ string, keys []string, args ...any) *redis.Cmd {
	return r.eval(ctx, keys, args...)
}

func TestAdmissionSharedLimitRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts, releases atomic.Int32
		unavailable := errors.New("redis unavailable")
		limiter := ratelimit.NewGatewayLimiter(&admissionRedisStub{eval: func(_ context.Context, keys []string, args ...any) *redis.Cmd {
			if len(keys) != 2 || keys[0] != "gw:conc:global:gateway" || keys[1] != "gw:leases:{gw:conc:global:gateway}" {
				t.Errorf("unexpected global keys %q", keys)
			}
			if args[0] == "release" {
				releases.Add(1)
				return redis.NewCmdResult(int64(1), nil)
			}
			switch attempts.Add(1) {
			case 1, 2:
				return redis.NewCmdResult(int64(0), nil)
			case 3:
				return redis.NewCmdResult(nil, unavailable)
			default:
				return redis.NewCmdResult(int64(1), nil)
			}
		}})
		defer limiter.Close()
		a := NewAdmission(limiter, 1, 3, time.Second)
		defer a.Close()
		first := enterAdmission(a, t.Context())
		second := enterAdmission(a, t.Context())
		third := enterAdmission(a, t.Context())
		time.Sleep(199 * time.Millisecond)
		checkAdmissionStats(t, a, 0, 3, 0, 0)
		if attempts := attempts.Load(); attempts != 2 {
			t.Fatalf("expected a single retry for three requests, got %d attempts", attempts)
		}
		time.Sleep(time.Millisecond)
		checkAdmission(t, first, true, unavailable)
		checkAdmission(t, second, true, nil)()
		checkAdmission(t, third, true, nil)()
		checkAdmissionStats(t, a, 0, 0, 0, 0)
		if attempts, releases := attempts.Load(), releases.Load(); attempts != 5 || releases != 2 {
			t.Fatalf("attempts=%d releases=%d", attempts, releases)
		}
	})
}

func TestAdmissionCancelWhileAcquiring(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		var releases atomic.Int32
		limiter := ratelimit.NewGatewayLimiter(&admissionRedisStub{eval: func(_ context.Context, _ []string, args ...any) *redis.Cmd {
			if args[0] == "acquire" {
				<-resume // 模拟服务端已成功，但响应仍在途中。
			} else {
				releases.Add(1)
			}
			return redis.NewCmdResult(int64(1), nil)
		}})
		defer limiter.Close()
		a := NewAdmission(limiter, 1, 2, time.Second)
		defer a.Close()
		a.updatePressure(true, 0)
		ctx, cancel := context.WithCancel(t.Context())
		first := enterAdmission(a, ctx)
		a.updatePressure(false, 0)
		checkAdmissionStats(t, a, 0, 1, 0, 0)
		cancel()
		checkAdmission(t, first, true, context.Canceled)
		second := enterAdmission(a, t.Context())
		checkAdmissionStats(t, a, 0, 1, 0, 0)
		close(resume)
		checkAdmission(t, second, true, nil)()
		checkAdmissionStats(t, a, 0, 0, 0, 0)
		if releases := releases.Load(); releases != 2 {
			t.Fatalf("got %d releases, want 2", releases)
		}
	})
}

func TestAdmissionPressureWhileAcquiring(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		var held atomic.Int32
		limiter := ratelimit.NewGatewayLimiter(&admissionRedisStub{eval: func(_ context.Context, _ []string, args ...any) *redis.Cmd {
			if args[0] == "acquire" {
				held.Add(1)
				<-resume
			} else {
				held.Add(-1)
			}
			return redis.NewCmdResult(int64(1), nil)
		}})
		defer limiter.Close()
		a := NewAdmission(limiter, 1, 2, time.Second)
		defer a.Close()
		first := enterAdmission(a, t.Context())
		a.updatePressure(true, 0)
		close(resume)
		checkAdmissionStats(t, a, 0, 1, 0, 0)
		if held.Load() != 0 {
			t.Fatal("queue retained a global lease while pressure was high")
		}
		a.updatePressure(false, 0)
		free := checkAdmission(t, first, true, nil)
		if held.Load() != 1 {
			t.Fatal("request resumed without a global lease")
		}
		free()
		checkAdmissionStats(t, a, 0, 0, 0, 0)
	})
}

func TestAdmissionConcurrentAcquisition(t *testing.T) {
	const limit = 8
	a := NewAdmission(nil, limit, 128, time.Second)
	defer a.Close()
	var running atomic.Int32
	var wg sync.WaitGroup
	for range 128 {
		wg.Go(func() {
			free, err := a.Acquire(t.Context())
			if err != nil {
				t.Errorf("unexpected acquire error: %v", err)
				return
			}
			if n := running.Add(1); n > limit {
				t.Errorf("concurrency %d exceeds limit", n)
			}
			time.Sleep(time.Millisecond)
			running.Add(-1)
			free()
			free()
		})
	}
	wg.Wait()
	if n, q, r, d := a.Stats(); n != 0 || q != 0 || r != 0 || d != 0 {
		t.Fatalf("active, queued, rejected, timedOut = %d %d %d %d", n, q, r, d)
	}
}

func TestAdmissionRedisSharedAcrossInstances(t *testing.T) {
	// 全局并发使用固定键，仅允许在显式提供的独占空库中测试，不能清理共享库的同名键。
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" || os.Getenv("TEST_ADMISSION_ISOLATED_REDIS") != "1" {
		t.Skip("需要 TEST_REDIS_URL 和 TEST_ADMISSION_ISOLATED_REDIS=1 指定独占空库")
	}
	newInstance := func() (*Admission, *redis.Client) {
		opts, err := redis.ParseURL(url)
		if err != nil || opts.DB == 0 {
			t.Fatal("TEST_REDIS_URL 需明确指定独占、非默认的 Redis 数据库")
		}
		client := redis.NewClient(opts)
		t.Cleanup(func() { _ = client.Close() })
		limiter := ratelimit.NewGatewayLimiter(client)
		t.Cleanup(limiter.Close)
		a := NewAdmission(limiter, 1, 1, 3*time.Second)
		t.Cleanup(a.Close)
		return a, client
	}
	a, first := newInstance()
	b, second := newInstance()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if n, err := first.DBSize(ctx).Result(); err != nil || n != 0 {
		t.Fatalf("拒绝写入非空或不可用的 Redis 测试库，键数 %d，错误 %v", n, err)
	}
	const counter = "gw:conc:global:gateway"
	const leases = "gw:leases:{gw:conc:global:gateway}"
	checkHeld := func(c *redis.Client) {
		t.Helper()
		if n, err := c.Get(ctx, counter).Int(); err != nil || n != 1 {
			t.Fatalf("unexpected global concurrency count %d, err=%v", n, err)
		}
		if n, err := c.ZCard(ctx, leases).Result(); err != nil || n != 1 {
			t.Fatalf("unexpected lease count %d, err=%v", n, err)
		}
	}
	freeA, err := a.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer freeA()
	checkHeld(second)
	result := make(chan admissionOutcome, 1)
	go func() {
		free, waited, err := b.AcquireWithWait(ctx)
		result <- admissionOutcome{free, waited, err}
	}()
	for {
		if active, queued, _, _ := b.Stats(); active == 0 && queued == 1 {
			break
		}
		select {
		case got := <-result:
			if got.release != nil {
				got.release()
			}
			t.Fatalf("second instance did not queue behind the first, err=%v", got.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	freeA()
	// 两个独立的调度器没有本地唤醒路径，B 必须通过重试自动拿到 A 释放的槽。
	got := <-result
	if got.release != nil {
		defer got.release()
	}
	if got.err != nil || got.release == nil || !got.waited {
		t.Fatalf("second instance did not resume, waited=%t err=%v", got.waited, got.err)
	}
	checkHeld(first)
	got.release()
	if n, err := first.Exists(ctx, counter, leases).Result(); err != nil || n != 0 {
		t.Fatalf("global concurrency keys left after release: %d, err=%v", n, err)
	}
}

func TestAdmissionLimitsGrowthBeforeEgressSamples(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := NewAdmission(nil, 5, 5, time.Second)
		defer a.Close()
		a.updatePressure(false, 2)
		first := checkAdmission(t, enterAdmission(a, t.Context()), false, nil)
		second := checkAdmission(t, enterAdmission(a, t.Context()), false, nil)
		third := enterAdmission(a, t.Context())
		fourth := enterAdmission(a, t.Context())
		checkAdmissionStats(t, a, 2, 2, 0, 0)
		first()
		checkAdmissionStats(t, a, 2, 1, 0, 0)
		a.updatePressure(false, 2)
		checkAdmissionStats(t, a, 3, 0, 0, 0)
		second()
		checkAdmission(t, third, true, nil)()
		checkAdmission(t, fourth, true, nil)()
		a.updatePressure(false, 0)
		for range 5 {
			defer checkAdmission(t, enterAdmission(a, t.Context()), false, nil)()
		}
		checkAdmissionStats(t, a, 5, 0, 0, 0)
	})
}

func TestAdmissionRechecksGrowthAfterRedisReply(t *testing.T) {
	for _, path := range []string{"direct", "queued"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				firstReply, lateReply := make(chan struct{}), make(chan struct{})
				var calls, held atomic.Int32
				limiter := ratelimit.NewGatewayLimiter(&admissionRedisStub{eval: func(_ context.Context, _ []string, args ...any) *redis.Cmd {
					if args[0] == "acquire" {
						held.Add(1)
						switch calls.Add(1) {
						case 2:
							<-firstReply
						case 3:
							<-lateReply
						}
					} else {
						held.Add(-1)
					}
					return redis.NewCmdResult(int64(1), nil)
				}})
				defer limiter.Close()
				a := NewAdmission(limiter, 5, 5, time.Second)
				defer a.Close()
				ctx := t.Context()
				a.updatePressure(false, 1)
				original := checkAdmission(t, enterAdmission(a, ctx), false, nil)
				a.updatePressure(false, 1)
				first := enterAdmission(a, ctx)
				// 先释放则直接取槽，后释放则由调度器处理队首。两次取槽都跨越下次采样。
				if path == "direct" {
					original()
				}
				late := enterAdmission(a, ctx)
				if path == "queued" {
					original()
				}
				synctest.Wait()
				if calls.Load() != 3 {
					t.Fatal("expected two pending Redis replies")
				}
				a.updatePressure(false, 1)
				close(firstReply)
				free := checkAdmission(t, first, false, nil)
				close(lateReply)
				checkAdmissionStats(t, a, 1, 1, 0, 0)
				if held.Load() != 1 {
					t.Fatal("late request retained an unused Redis lease")
				}
				free()
				checkAdmission(t, late, true, nil)()
				checkAdmissionStats(t, a, 0, 0, 0, 0)
			})
		})
	}
}
