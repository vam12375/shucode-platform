package ratelimit

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	concurrencyLeaseMs      = int64(300_000)
	defaultConcurrencyRenew = 60 * time.Second
)

// GatewayLimiter:网关的 RPM/TPM/并发限流。
// Redis 配置时跨实例共享；未配置时退化为进程内（单实例语义）。
// 所有方法在 limit<=0 时直接放行（0 = 不限）。
type GatewayLimiter struct {
	client        redis.UniversalClient
	mem           *memGatewayLimiter
	memberPrefix  string
	memberSeq     atomic.Uint64
	renewMu       sync.Mutex
	activeKeys    map[string]map[string]struct{}
	renewStarted  bool
	renewInterval time.Duration
	stopRenew     chan struct{}
	renewDone     chan struct{}
	closeOnce     sync.Once
	closed        bool
}

func NewGatewayLimiter(client redis.UniversalClient) *GatewayLimiter {
	return &GatewayLimiter{
		client:        client,
		mem:           newMemGatewayLimiter(),
		memberPrefix:  uuid.NewString() + ":",
		activeKeys:    map[string]map[string]struct{}{},
		renewInterval: defaultConcurrencyRenew,
		stopRenew:     make(chan struct{}),
		renewDone:     make(chan struct{}),
	}
}

// Close 停止实例级集中续租后台循环，应在停机关闭 Redis 前调用。
func (l *GatewayLimiter) Close() {
	if l == nil {
		return
	}
	l.closeOnce.Do(func() {
		l.renewMu.Lock()
		l.closed = true
		started := l.renewStarted
		l.renewMu.Unlock()
		close(l.stopRenew)
		if started {
			<-l.renewDone
		}
	})
}

func (l *GatewayLimiter) trackActiveConcurrencyKey(redisKey, member string) {
	l.renewMu.Lock()
	defer l.renewMu.Unlock()
	if l.closed {
		return
	}
	if l.activeKeys[redisKey] == nil {
		l.activeKeys[redisKey] = make(map[string]struct{})
	}
	l.activeKeys[redisKey][member] = struct{}{}
	if !l.renewStarted {
		l.renewStarted = true
		interval := l.renewInterval
		if interval <= 0 {
			interval = defaultConcurrencyRenew
		}
		go l.runRenewalLoop(interval)
	}
}

func (l *GatewayLimiter) untrackActiveConcurrencyKey(redisKey, member string) {
	l.renewMu.Lock()
	defer l.renewMu.Unlock()
	delete(l.activeKeys[redisKey], member)
	if len(l.activeKeys[redisKey]) == 0 {
		delete(l.activeKeys, redisKey)
	}
}

func (l *GatewayLimiter) runRenewalLoop(interval time.Duration) {
	defer close(l.renewDone)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-l.stopRenew:
			return
		case <-ticker.C:
			l.renewActiveKeys()
		}
	}
}

// 保留旧版读取的整数键。新键使用相同的 Redis Cluster 哈希槽，成员是单次请求的租约 ID。
func concurrencyKeys(counter string) []string {
	return []string{counter, "gw:leases:{" + counter + "}"}
}

// 单一后台循环按团队或 API Key 汇总本实例仍持有的租约。快照之后可能发生释放，
// Lua 只续期仍存活的成员，避免迟到的批处理把已释放的请求重新加入。
func (l *GatewayLimiter) renewActiveKeys() {
	if l.client == nil {
		return
	}
	l.renewMu.Lock()
	if len(l.activeKeys) == 0 {
		l.renewMu.Unlock()
		return
	}
	active := make(map[string][]any, len(l.activeKeys))
	for key, set := range l.activeKeys {
		members := make([]any, 0, len(set))
		for member := range set {
			members = append(members, member)
		}
		active[key] = members
	}
	l.renewMu.Unlock()

	renewCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pipe := l.client.Pipeline()
	for key, members := range active {
		// 限制单条 Lua 的执行时间。Pipeline 入队无法处理 NOSCRIPT，直接 EVAL 兼容清缓存。
		for batch := range slices.Chunk(members, 256) {
			args := append([]any{"renew", concurrencyLeaseMs}, batch...)
			redisConcurrency.Eval(renewCtx, pipe, concurrencyKeys(key), args...)
		}
	}
	_, _ = pipe.Exec(renewCtx)
}

func (l *GatewayLimiter) nextMember() string {
	// Redis 有序集合的成员跨实例共享，实例前缀避免同一毫秒的进程内序号重合后覆盖计数。
	var buf [64]byte
	member := append(buf[:0], l.memberPrefix...)
	member = strconv.AppendUint(member, l.memberSeq.Add(1), 10)
	return string(member)
}

func (l *GatewayLimiter) AllowRPM(ctx context.Context, key string, limit int64) (bool, error) {
	if limit <= 0 {
		return true, nil
	}
	nowTime := time.Now()
	if l.client == nil {
		return l.mem.allowRPM(key, limit, nowTime), nil
	}
	result, err := redisAllowRPM.Run(ctx, l.client,
		[]string{"gw:rpm:" + key}, nowTime.UnixMilli(), int64(time.Minute/time.Millisecond), limit,
		l.nextMember()).Int64()
	if err != nil {
		return false, err
	}
	return result == 1, nil
}

func (l *GatewayLimiter) AllowTPM(ctx context.Context, key string, limit, cost int64) (bool, error) {
	if limit <= 0 {
		return true, nil
	}
	if cost < 1 {
		cost = 1
	}
	if l.client == nil {
		return l.mem.allowTPM(key, limit, cost, time.Now()), nil
	}
	minute := time.Now().Unix() / 60
	redisKey := "gw:tpm:" + key + ":" + strconv.FormatInt(minute, 10)
	result, err := redisAllowTPM.Run(ctx, l.client, []string{redisKey}, cost, 120_000, limit).Int64()
	if err != nil {
		return false, err
	}
	return result == 1, nil
}

// AcquireConcurrency:返回 release（必须调用）与是否获得槽位。
func (l *GatewayLimiter) AcquireConcurrency(ctx context.Context, key string, limit int64) (func(), bool, error) {
	if limit <= 0 {
		return func() {}, true, nil
	}
	if l.client == nil {
		ok := l.mem.acquire(key, limit)
		if !ok {
			return func() {}, false, nil
		}
		var once sync.Once
		return func() { once.Do(func() { l.mem.release(key) }) }, true, nil
	}
	redisKey := "gw:conc:" + key
	keys := concurrencyKeys(redisKey)
	member := l.nextMember()
	result, err := redisConcurrency.Run(ctx, l.client, keys, "acquire", concurrencyLeaseMs, member, limit).Int64()
	if err != nil {
		return func() {}, false, err
	}
	if result != 1 {
		return func() {}, false, nil
	}
	// 登记至实例级集中续租表，由单一后台循环每 60s 按唯一 key 批量续租。
	l.trackActiveConcurrencyKey(redisKey, member)
	var once sync.Once
	release := func() {
		once.Do(func() {
			l.untrackActiveConcurrencyKey(redisKey, member)
			// 请求 ctx 可能已取消，释放必须用独立 ctx。
			releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = redisConcurrency.Run(releaseCtx, l.client, keys, "release", concurrencyLeaseMs, member).Err()
		})
	}
	return release, true, nil
}

var (
	redisAllowRPM = redis.NewScript(`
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
return 0`)

	redisAllowTPM = redis.NewScript(`
local key = KEYS[1]
local cost = tonumber(ARGV[1])
local ttl = tonumber(ARGV[2])
local current = redis.call('INCRBY', key, cost)
if current == cost then
  redis.call('PEXPIRE', key, ttl)
end
local max = tonumber(ARGV[3])
if current > max then
  return 0
end
return 1`)

	// 旧版对团队总计数续期，实例退出时遗留的槽位会被其他请求一直续租。
	// 使用 Redis 时钟为每个成员独立计时，清理、准入、释放与兼容计数更新在同一脚本内完成。
	// 滚动升级期间，整数总数减去清理前的成员数就是旧版持有量，不能覆盖或重复扣减。
	redisConcurrency = redis.NewScript(`
local counter, leases = KEYS[1], KEYS[2]
local op, ttl = ARGV[1], tonumber(ARGV[2])
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
local total = tonumber(redis.call('GET', counter) or '0')
local count = redis.call('ZCARD', leases)
local legacy = math.max(0, total - count)
count = count - redis.call('ZREMRANGEBYSCORE', leases, '-inf', now)
local result = 0
if op == 'acquire' then
  if redis.call('ZSCORE', leases, ARGV[3]) then
    result = 1
  elseif legacy + count < tonumber(ARGV[4]) then
    result = redis.call('ZADD', leases, now + ttl, ARGV[3])
    count = count + result
  end
elseif op == 'release' then
  result = redis.call('ZREM', leases, ARGV[3])
  count = count - result
elseif op == 'renew' then
  for i = 3, #ARGV do
    if redis.call('ZSCORE', leases, ARGV[i]) then
      redis.call('ZADD', leases, now + ttl, ARGV[i])
      result = result + 1
    end
  end
end
local current = legacy + count
if current == 0 then
  redis.call('DEL', counter)
elseif result > 0 or current ~= total then
  redis.call('SET', counter, current, 'PX', ttl)
  redis.call('PEXPIRE', leases, ttl)
end
return result`)
)

const (
	defaultGatewayMemMaxKeys    = 16384
	defaultGatewayMemSweepEvery = 1024
)

// memGatewayLimiter:Redis 不可用时的单实例回退。
type memGatewayLimiter struct {
	mu           sync.Mutex
	maxKeys      int
	rpm          map[string][]time.Time
	tpm          map[string]memTokenWindow
	inflight     map[string]int64
	rpmOps       int
	tpmOps       int
	lastRPMSweep time.Time
	lastTPMSweep time.Time
}

type memTokenWindow struct {
	start time.Time
	used  int64
}

func newMemGatewayLimiter() *memGatewayLimiter {
	return &memGatewayLimiter{
		maxKeys:  defaultGatewayMemMaxKeys,
		rpm:      map[string][]time.Time{},
		tpm:      map[string]memTokenWindow{},
		inflight: map[string]int64{},
	}
}

func (m *memGatewayLimiter) allowRPM(key string, limit int64, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	m.rpmOps++
	if m.maxKeys <= 0 {
		m.maxKeys = defaultGatewayMemMaxKeys
	}
	if len(m.rpm) >= m.maxKeys || (m.rpmOps >= defaultGatewayMemSweepEvery && (m.lastRPMSweep.IsZero() || now.Sub(m.lastRPMSweep) >= 30*time.Second || now.Before(m.lastRPMSweep))) {
		m.sweepRPMLocked(cutoff, now)
	}
	times := m.rpm[key]
	kept := trimExpiredTimes(times, cutoff)
	if int64(len(kept)) >= limit {
		if len(kept) == 0 {
			delete(m.rpm, key)
		} else {
			m.rpm[key] = shrinkTimeSlice(kept)
		}
		return false
	}
	if _, exists := m.rpm[key]; !exists && len(m.rpm) >= m.maxKeys {
		m.evictOldestRPMLocked()
	}
	m.rpm[key] = append(shrinkTimeSlice(kept), now)
	return true
}

func (m *memGatewayLimiter) sweepRPMLocked(cutoff, now time.Time) {
	m.rpmOps = 0
	m.lastRPMSweep = now
	for k, times := range m.rpm {
		kept := trimExpiredTimes(times, cutoff)
		if len(kept) == 0 {
			delete(m.rpm, k)
		} else {
			m.rpm[k] = shrinkTimeSlice(kept)
		}
	}
}

func (m *memGatewayLimiter) evictOldestRPMLocked() {
	var oldestKey string
	var oldestAt time.Time
	first := true
	for k, times := range m.rpm {
		if len(times) == 0 {
			delete(m.rpm, k)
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
		delete(m.rpm, oldestKey)
	}
}

func (m *memGatewayLimiter) allowTPM(key string, limit, cost int64, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tpmOps++
	if m.maxKeys <= 0 {
		m.maxKeys = defaultGatewayMemMaxKeys
	}
	if len(m.tpm) >= m.maxKeys || (m.tpmOps >= defaultGatewayMemSweepEvery && (m.lastTPMSweep.IsZero() || now.Sub(m.lastTPMSweep) >= 30*time.Second || now.Before(m.lastTPMSweep))) {
		m.sweepTPMLocked(now)
	}
	window := m.tpm[key]
	if now.Sub(window.start) >= time.Minute {
		window = memTokenWindow{start: now}
	}
	window.used += cost
	if _, exists := m.tpm[key]; !exists && len(m.tpm) >= m.maxKeys {
		m.evictOldestTPMLocked()
	}
	m.tpm[key] = window
	return window.used <= limit
}

func (m *memGatewayLimiter) sweepTPMLocked(now time.Time) {
	m.tpmOps = 0
	m.lastTPMSweep = now
	for k, w := range m.tpm {
		if now.Sub(w.start) >= time.Minute {
			delete(m.tpm, k)
		}
	}
}

func (m *memGatewayLimiter) evictOldestTPMLocked() {
	var oldestKey string
	var oldestAt time.Time
	first := true
	for k, w := range m.tpm {
		if first || w.start.Before(oldestAt) {
			first = false
			oldestKey = k
			oldestAt = w.start
		}
	}
	if !first {
		delete(m.tpm, oldestKey)
	}
}

func (m *memGatewayLimiter) acquire(key string, limit int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inflight[key] >= limit {
		return false
	}
	m.inflight[key]++
	return true
}

func (m *memGatewayLimiter) release(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// 归零后删除键，防止历史团队/API Key 计数项永久滞留 map。
	if m.inflight[key] > 1 {
		m.inflight[key]--
	} else {
		delete(m.inflight, key)
	}
}
