// Package ratelimit:登录/表单防爆破的滑动窗口限流。
// 复合键语义(如登录 ip:email)由调用方拼装;共享窗口走 Redis(specs/go-rewrite.md §4),
// REDIS_URL 未设时回退进程内实现(单实例语义,等同旧 TS 行为)。
package ratelimit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

type Limiter interface {
	// Allow:窗口内首次达到上限后拒绝。Redis 故障时返回 err,
	// 调用方按 fail-open 处理(与旧实现「该实例限流失效」等价)。
	Allow(ctx context.Context, key string) (bool, error)
}

type Window struct {
	Window time.Duration
	Max    int
}

// Rule 是 CompositeAllow 的一个限流桶；Limiter 为 nil 时跳过（便于测试/逐步启用）。
// RetryAfter 用于把被拒桶的窗口长度回传给客户端；零值由调用方决定兜底值。
type Rule struct {
	Limiter    Limiter
	Key        string
	RetryAfter time.Duration
}

// CompositeAllow 依次检查多个桶，任一拒绝即拒绝；用于登录的账号/IP 多级桶。
func CompositeAllow(ctx context.Context, rules ...Rule) (bool, error) {
	allowed, _, err := CompositeAllowWithRetry(ctx, rules...)
	return allowed, err
}

// CompositeAllowWithRetry 与 CompositeAllow 语义一致，但额外返回首个拒绝桶的
// RetryAfter。登录接口据此下发 Retry-After，避免客户端只能盲目重试。
func CompositeAllowWithRetry(ctx context.Context, rules ...Rule) (bool, time.Duration, error) {
	for _, rule := range rules {
		if rule.Limiter == nil {
			continue
		}
		allowed, err := rule.Limiter.Allow(ctx, rule.Key)
		if err != nil {
			return false, 0, err
		}
		if !allowed {
			return false, rule.RetryAfter, nil
		}
	}
	return true, 0, nil
}

// hashKey 把调用方拼装的业务键收敛成固定长度，避免长邮箱/伪造前缀直接成为
// Redis ZSET 成员或进程内 map 的长键。
func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// ---- 进程内滑动窗口(登录接口,参数 5min/10 次) ----

const (
	defaultInProcMaxKeys    = 65536
	defaultInProcSweepEvery = 1024
	defaultInProcShrinkCap  = 64
)

type InProc struct {
	cfg       Window
	maxKeys   int
	mu        sync.Mutex
	hit       map[string][]time.Time
	ops       int
	lastSweep time.Time
}

func NewInProc(cfg Window) *InProc {
	return &InProc{
		cfg:     cfg,
		maxKeys: defaultInProcMaxKeys,
		hit:     map[string][]time.Time{},
	}
}

func (l *InProc) Allow(_ context.Context, key string) (bool, error) {
	return l.allowAt(key, time.Now()), nil
}

func (l *InProc) allowAt(key string, now time.Time) bool {
	key = hashKey(key)
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.cfg.Window)
	l.ops++
	// 定期或达到容量阈值时摊还清理过期桶，防止无 Redis 模式下大量随机 IP/账号键无界增长触发 OOM。
	if l.maxKeys <= 0 {
		l.maxKeys = defaultInProcMaxKeys
	}
	if len(l.hit) >= l.maxKeys || (l.ops >= defaultInProcSweepEvery && (l.lastSweep.IsZero() || now.Sub(l.lastSweep) >= l.cfg.Window/2 || now.Before(l.lastSweep))) {
		l.sweepLocked(cutoff, now)
	}
	times := l.hit[key]
	kept := trimExpiredTimes(times, cutoff)
	if len(kept) >= l.cfg.Max {
		if len(kept) == 0 {
			delete(l.hit, key)
		} else {
			l.hit[key] = shrinkTimeSlice(kept)
		}
		return false
	}
	if _, exists := l.hit[key]; !exists && len(l.hit) >= l.maxKeys {
		// 全部键均未过期且触达上限时，淘汰最旧活跃键以保证内存严格有界。
		l.evictOldestLocked()
	}
	l.hit[key] = append(shrinkTimeSlice(kept), now)
	return true
}

func (l *InProc) sweepLocked(cutoff, now time.Time) {
	l.ops = 0
	l.lastSweep = now
	for k, times := range l.hit {
		kept := trimExpiredTimes(times, cutoff)
		if len(kept) == 0 {
			delete(l.hit, k)
		} else {
			l.hit[k] = shrinkTimeSlice(kept)
		}
	}
}

func (l *InProc) evictOldestLocked() {
	var oldestKey string
	var oldestAt time.Time
	first := true
	for k, times := range l.hit {
		if len(times) == 0 {
			delete(l.hit, k)
			return
		}
		last := times[len(times)-1]
		if first || last.Before(oldestAt) {
			first = false
			oldestKey = k
			oldestAt = last
		}
	}
	if !first {
		delete(l.hit, oldestKey)
	}
}

func trimExpiredTimes(times []time.Time, cutoff time.Time) []time.Time {
	kept := times[:0]
	for _, at := range times {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	return kept
}

func shrinkTimeSlice(kept []time.Time) []time.Time {
	if cap(kept) > defaultInProcShrinkCap && len(kept)*4 < cap(kept) {
		shrunk := make([]time.Time, len(kept))
		copy(shrunk, kept)
		return shrunk
	}
	return kept
}

// ---- Redis 共享窗口(ZSET,原子 Lua:清旧 + 计数 + 记录) ----

type RedisLimiter struct {
	cfg    Window
	client redis.UniversalClient
	script *redis.Script
}

func NewRedis(client redis.UniversalClient, cfg Window) *RedisLimiter {
	return &RedisLimiter{
		cfg:    cfg,
		client: client,
		script: redis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local max = tonumber(ARGV[3])
redis.call('ZREMRANGEBYSCORE', key, '-inf', now - window)
local count = redis.call('ZCARD', key)
if count < max then
  redis.call('ZADD', key, now, ARGV[4])
  redis.call('PEXPIRE', key, window)
  return 1
end
return 0`),
	}
}

func (l *RedisLimiter) Allow(ctx context.Context, key string) (bool, error) {
	nowMs := time.Now().UnixMilli()
	hashed := hashKey(key)
	member := hashed + ":" + time.Now().Format(time.RFC3339Nano)
	result, err := l.script.Run(ctx, l.client,
		[]string{"ratelimit:" + hashed},
		nowMs,
		l.cfg.Window.Milliseconds(),
		l.cfg.Max,
		member,
	).Int64()
	if err != nil {
		return false, err
	}
	return result == 1, nil
}
