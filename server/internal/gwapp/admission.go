package gwapp

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/ratelimit"
)

var (
	ErrQueueFull       = errors.New("gateway admission queue full")
	ErrQueueTimeout    = errors.New("gateway admission queue timed out")
	ErrAdmissionClosed = errors.New("gateway admission closed")
)

const (
	globalAdmissionKey = "global:gateway"
	remoteRetry        = 100 * time.Millisecond
	recoveryWindow     = 50 * time.Millisecond
	recoveryBurst      = 3
)

// Admission 的等待队列只属于本进程。全局槽与团队、密钥槽分别计数，
// 共享 GatewayLimiter 的续租循环。队列内尚未拿到槽的请求不占用全局额度。
type Admission struct {
	limiter      *ratelimit.GatewayLimiter
	limit, queue int
	wait         time.Duration

	mu                 sync.Mutex
	active, probing    int
	sampleLimit        int
	rejected, timedOut uint64
	blocked, closed    bool
	waiters            list.List
	wake               chan struct{}
	stopped            chan struct{}
	nextProbe          time.Time
	recoverAt          time.Time
	burst              int
}

type admissionWaiter struct {
	ctx   context.Context
	elem  *list.Element
	ready chan admissionResult
}

type admissionResult struct {
	release func()
	err     error
}

func NewAdmission(limiter *ratelimit.GatewayLimiter, limit, queue int, wait time.Duration) *Admission {
	if limiter == nil {
		limiter = ratelimit.NewGatewayLimiter(nil)
	}
	a := &Admission{
		limiter: limiter, limit: limit, queue: queue, wait: wait,
		wake: make(chan struct{}, 1), stopped: make(chan struct{}),
	}
	go a.dispatch()
	return a
}

func (a *Admission) Stats() (active, queued int, rejected, timedOut uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active, a.waiters.Len(), a.rejected, a.timedOut
}

func (a *Admission) signal() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// 每个带宽采样周期只允许活跃量净增 step，已完成的请求可以立即补位。
// 仅在有出口保护时启用，否则按全局硬上限准入。
func (a *Admission) updatePressure(blocked bool, step int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	limit := 0
	if step > 0 {
		limit = a.active + step
	}
	if a.blocked == blocked && a.sampleLimit == limit {
		return
	}
	resuming := a.blocked && !blocked
	a.blocked, a.sampleLimit = blocked, limit
	if resuming && a.waiters.Len() != 0 && a.recoverAt.IsZero() {
		// 解除压力后一次唤醒全部等待请求会立即再次打满带宽。仅对积压阶段限速。
		a.recoverAt = time.Now().Add(recoveryWindow)
		a.burst = recoveryBurst
	}
	a.signal()
}

// Close 停止新准入和排队，已放行的请求仍由调用者在结束时释放。
func (a *Admission) Close() {
	a.mu.Lock()
	if !a.closed {
		a.closed = true
		for e := a.waiters.Front(); e != nil; e = a.waiters.Front() {
			a.finish(e.Value.(*admissionWaiter), nil, ErrAdmissionClosed)
		}
		a.signal()
	}
	a.mu.Unlock()
	<-a.stopped
}

func (a *Admission) Acquire(ctx context.Context) (func(), error) {
	release, _, err := a.AcquireWithWait(ctx)
	return release, err
}

func (a *Admission) available() bool {
	n := a.active + a.probing
	return !a.blocked && (a.limit <= 0 || n < a.limit) && (a.sampleLimit == 0 || n < a.sampleLimit)
}

// Redis 往返期间新的采样可能下调上限。拿到槽后按实际已放行数量复核，
// 其他尚未返回的请求会分别复核，不能把它们算作已经占用的增长名额。
func (a *Admission) canGrant() bool {
	return !a.blocked && (a.sampleLimit == 0 || a.active < a.sampleLimit)
}

// AcquireWithWait 的 waited 表示请求曾进入 FIFO，调用者应在放行后重验身份。
// 无积压时并行获取槽位，避免让所有正常请求排队等待一次次 Redis 往返。
func (a *Admission) AcquireWithWait(ctx context.Context) (release func(), waited bool, err error) {
	a.mu.Lock()
	if err = ctx.Err(); err != nil {
		a.mu.Unlock()
		return nil, false, err
	}
	if a.closed {
		a.mu.Unlock()
		return nil, false, ErrAdmissionClosed
	}
	var rollback func()
	if a.waiters.Len() == 0 && a.available() {
		a.probing++
		a.mu.Unlock()
		free, ok, probeErr := a.limiter.AcquireConcurrency(ctx, globalAdmissionKey, int64(a.limit))
		a.mu.Lock()
		a.probing--
		if a.waiters.Len() != 0 {
			a.signal()
		}
		switch {
		case ctx.Err() != nil:
			err = ctx.Err()
		case a.closed:
			err = ErrAdmissionClosed
		case probeErr != nil:
			err = probeErr
		case ok && a.canGrant() && a.recoverAt.IsZero():
			release = a.grant(free)
			a.mu.Unlock()
			return release, false, nil
		case ok:
			// 带宽保护暂时不允许放行。先登记等待，解锁后归还迟到的槽位。
			rollback = free
		default:
			// 本地尚有空位却拿不到全局槽，其他实例的释放不会通知本进程。
			a.nextProbe = time.Now().Add(remoteRetry)
		}
		if err != nil {
			a.mu.Unlock()
			if ok {
				free()
			}
			return nil, false, err
		}
	}
	if a.waiters.Len() >= a.queue || a.wait <= 0 {
		a.rejected++
		a.mu.Unlock()
		if rollback != nil {
			rollback()
		}
		return nil, false, ErrQueueFull
	}
	waitCtx, cancel := context.WithTimeoutCause(ctx, a.wait, ErrQueueTimeout)
	defer cancel()
	w := &admissionWaiter{ctx: waitCtx, ready: make(chan admissionResult, 1)}
	w.elem = a.waiters.PushBack(w)
	if a.waiters.Len() == 1 {
		a.signal()
	}
	a.mu.Unlock()
	if rollback != nil {
		rollback()
	}

	var result admissionResult
	select {
	case result = <-w.ready:
	case <-waitCtx.Done():
		a.mu.Lock()
		if w.elem != nil {
			a.finish(w, nil, waitError(w.ctx))
			a.signal()
		}
		a.mu.Unlock()
		result = <-w.ready
	}
	if result.release != nil && ctx.Err() != nil {
		result.release()
		return nil, true, ctx.Err()
	}
	return result.release, true, result.err
}

func waitError(ctx context.Context) error {
	if context.Cause(ctx) == ErrQueueTimeout {
		return ErrQueueTimeout
	}
	return ctx.Err()
}

// 以下队列和计数变更均在 mu 内完成。结果通道只写一次，取消和取槽竞态也有唯一所有者。
func (a *Admission) finish(w *admissionWaiter, release func(), err error) {
	a.waiters.Remove(w.elem)
	w.elem = nil
	if err == ErrQueueTimeout {
		a.timedOut++
	}
	if a.waiters.Len() == 0 {
		a.recoverAt = time.Time{}
		a.nextProbe = time.Time{}
	}
	w.ready <- admissionResult{release, err}
}

func (a *Admission) grant(free func()) func() {
	a.active++
	return sync.OnceFunc(func() {
		free()
		a.mu.Lock()
		a.active--
		a.nextProbe = time.Time{}
		if a.waiters.Len() != 0 {
			a.signal()
		}
		a.mu.Unlock()
	})
}

// 只有调度协程会重试队首请求。单机满槽或带宽阻塞时仅等待状态变化，无定时轮询。
func (a *Admission) dispatch() {
	defer close(a.stopped)
	for {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return
		}
		front := a.waiters.Front()
		if front == nil || !a.available() {
			a.mu.Unlock()
			<-a.wake
			continue
		}
		now := time.Now()
		due := a.nextProbe
		if !a.recoverAt.IsZero() {
			if !now.Before(a.recoverAt) {
				a.recoverAt = now.Add(recoveryWindow)
				a.burst = recoveryBurst
			}
			if a.burst == 0 && a.recoverAt.After(due) {
				due = a.recoverAt
			}
		}
		if delay := due.Sub(now); delay > 0 {
			a.mu.Unlock()
			select {
			case <-a.wake:
			case <-time.After(delay):
			}
			continue
		}
		w := front.Value.(*admissionWaiter)
		if w.ctx.Err() != nil {
			a.finish(w, nil, waitError(w.ctx))
			a.mu.Unlock()
			continue
		}
		a.probing++
		a.mu.Unlock()
		free, ok, err := a.limiter.AcquireConcurrency(w.ctx, globalAdmissionKey, int64(a.limit))
		a.mu.Lock()
		a.probing--
		switch {
		case w.elem == nil:
			// 超时、客户端断开或关闭已将请求摘除，不能将迟到的槽转交给其他请求。
		case w.ctx.Err() != nil:
			a.finish(w, nil, waitError(w.ctx))
		case err != nil:
			a.finish(w, nil, err)
		case !ok:
			a.nextProbe = time.Now().Add(remoteRetry)
		case a.canGrant():
			if !a.recoverAt.IsZero() {
				a.burst--
			}
			a.finish(w, a.grant(free), nil)
			ok = false
		}
		a.mu.Unlock()
		if ok {
			free()
		}
	}
}
