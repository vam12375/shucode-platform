package ratelimit

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestGatewayLimiterRPM(t *testing.T) {
	limiter := NewGatewayLimiter(nil)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		allowed, err := limiter.AllowRPM(ctx, "team-rpm", 2)
		if err != nil || !allowed {
			t.Fatalf("第 %d 次应放行: %v", i+1, err)
		}
	}
	if allowed, err := limiter.AllowRPM(ctx, "team-rpm", 2); err != nil || allowed {
		t.Fatalf("超过 RPM 应拒绝: %v %v", allowed, err)
	}
	if allowed, _ := limiter.AllowRPM(ctx, "team-rpm", 0); !allowed {
		t.Fatal("limit=0 应不限制")
	}
}

func TestGatewayLimiterRPMMembersAreUniqueAcrossInstances(t *testing.T) {
	a, b := NewGatewayLimiter(nil), NewGatewayLimiter(nil)
	aFirst, bFirst := a.nextMember(), b.nextMember()
	if aFirst == bFirst || aFirst == a.nextMember() || bFirst == b.nextMember() {
		t.Fatal("RPM 成员必须在单实例内和跨实例保持唯一")
	}
}

func TestGatewayLimiterTPM(t *testing.T) {
	limiter := NewGatewayLimiter(nil)
	ctx := context.Background()
	if allowed, err := limiter.AllowTPM(ctx, "team-tpm", 100, 60); err != nil || !allowed {
		t.Fatalf("首笔 TPM 应放行: %v %v", allowed, err)
	}
	if allowed, err := limiter.AllowTPM(ctx, "team-tpm", 100, 60); err != nil || allowed {
		t.Fatalf("超过 TPM 应拒绝: %v %v", allowed, err)
	}
}

func gatewayTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过 Redis 网关限流测试")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	opts.DB = 15
	client := redis.NewClient(opts)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestGatewayLimiterRedisTMPScript(t *testing.T) {
	client := gatewayTestRedis(t)
	ctx := context.Background()
	keys, _ := client.Keys(ctx, "gw:tpm:redis-tpm:*").Result()
	if len(keys) > 0 {
		_ = client.Del(ctx, keys...).Err()
	}
	limiter := NewGatewayLimiter(client)
	if allowed, err := limiter.AllowTPM(ctx, "redis-tpm", 10, 6); err != nil || !allowed {
		t.Fatalf("首笔 Redis TPM 应放行: %v %v", allowed, err)
	}
	if allowed, err := limiter.AllowTPM(ctx, "redis-tpm", 10, 6); err != nil || allowed {
		t.Fatalf("超过 Redis TPM 应拒绝: %v %v", allowed, err)
	}
}

func TestGatewayLimiterRedisConcurrencyScript(t *testing.T) {
	client := gatewayTestRedis(t)
	ctx := context.Background()
	limiter := NewGatewayLimiter(client)
	defer limiter.Close()
	key := "redis-conc-" + limiter.nextMember()
	release, ok, err := limiter.AcquireConcurrency(ctx, key, 1)
	if err != nil || !ok {
		t.Fatalf("首个 Redis 并发槽应获得: %v %v", ok, err)
	}
	if _, ok, _ := limiter.AcquireConcurrency(ctx, key, 1); ok {
		t.Fatal("超过 Redis 并发上限应拒绝")
	}
	release()
	release() // 幂等释放不应把计数压到负数。
	release2, ok, err := limiter.AcquireConcurrency(ctx, key, 1)
	if err != nil || !ok {
		t.Fatalf("释放后应可再次获得: %v %v", ok, err)
	}
	release2()
}

func TestGatewayLimiterRedisConcurrencyRenewsActiveLease(t *testing.T) {
	client := gatewayTestRedis(t)
	ctx := context.Background()
	limiter := NewGatewayLimiter(client)
	defer limiter.Close()
	key := "redis-renew-" + limiter.nextMember()
	release, ok, err := limiter.AcquireConcurrency(ctx, key, 1)
	if err != nil || !ok {
		t.Fatalf("首个 Redis 并发槽应获得: %v %v", ok, err)
	}
	defer release()
	redisKey := "gw:conc:" + key
	if err := client.PExpire(ctx, redisKey, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	limiter.renewActiveKeys()
	if ttl, err := client.PTTL(ctx, redisKey).Result(); err != nil || ttl < 4*time.Minute {
		t.Fatalf("Redis 并发槽应续租: %v %v", ttl, err)
	}
}

func TestGatewayLimiterConcurrency(t *testing.T) {
	limiter := NewGatewayLimiter(nil)
	ctx := context.Background()
	release, ok, err := limiter.AcquireConcurrency(ctx, "team-conc", 1)
	if err != nil || !ok {
		t.Fatalf("首个并发槽应获得: %v %v", ok, err)
	}
	if _, ok, _ := limiter.AcquireConcurrency(ctx, "team-conc", 1); ok {
		t.Fatal("超过并发上限应拒绝")
	}
	release()
	release() // 幂等释放不应把计数压到负数。
	if len(limiter.mem.inflight) != 0 {
		t.Fatalf("释放归零后应删除 inflight 键，实际残留 %d", len(limiter.mem.inflight))
	}
	_, ok, err = limiter.AcquireConcurrency(ctx, "team-conc", 1)
	if err != nil || !ok {
		t.Fatalf("释放后应可再次获得: %v %v", ok, err)
	}
}

func TestMemGatewayLimiterEvictsExpiredKeys(t *testing.T) {
	m := newMemGatewayLimiter()
	m.maxKeys = 4
	now := time.Now()
	for i := 0; i < 10; i++ {
		ts := now.Add(time.Duration(i) * time.Second)
		if !m.allowRPM(fmt.Sprintf("rpm-%d", i), 5, ts) {
			t.Fatalf("rpm-%d should pass", i)
		}
		if !m.allowTPM(fmt.Sprintf("tpm-%d", i), 100, 10, ts) {
			t.Fatalf("tpm-%d should pass", i)
		}
		if len(m.rpm) > m.maxKeys || len(m.tpm) > m.maxKeys {
			t.Fatalf("mem limiter exceeded maxKeys: rpm=%d tpm=%d", len(m.rpm), len(m.tpm))
		}
	}
	later := now.Add(5 * time.Minute)
	if !m.allowRPM("rpm-fresh", 5, later) || !m.allowTPM("tpm-fresh", 100, 10, later) {
		t.Fatal("fresh keys after expiry should pass")
	}
	if len(m.rpm) != 1 || len(m.tpm) != 1 {
		t.Fatalf("expired keys not evicted: rpm=%d tpm=%d", len(m.rpm), len(m.tpm))
	}
}

func TestGatewayLimiterCentralizedRenewalRefcountAndClose(t *testing.T) {
	limiter := NewGatewayLimiter(nil)
	limiter.renewInterval = 50 * time.Millisecond
	limiter.trackActiveConcurrencyKey("gw:conc:team-a", "a1")
	limiter.trackActiveConcurrencyKey("gw:conc:team-a", "a2")
	limiter.trackActiveConcurrencyKey("gw:conc:team-b", "b1")

	limiter.renewMu.Lock()
	if len(limiter.activeKeys["gw:conc:team-a"]) != 2 || len(limiter.activeKeys["gw:conc:team-b"]) != 1 || !limiter.renewStarted {
		limiter.renewMu.Unlock()
		t.Fatalf("unexpected activeKeys state: %+v started=%v", limiter.activeKeys, limiter.renewStarted)
	}
	limiter.renewMu.Unlock()

	limiter.untrackActiveConcurrencyKey("gw:conc:team-a", "a1")
	limiter.untrackActiveConcurrencyKey("gw:conc:team-a", "a2")
	limiter.untrackActiveConcurrencyKey("gw:conc:team-b", "b1")

	limiter.renewMu.Lock()
	if len(limiter.activeKeys) != 0 {
		limiter.renewMu.Unlock()
		t.Fatalf("expected activeKeys empty after release, got %+v", limiter.activeKeys)
	}
	limiter.renewMu.Unlock()

	// Close 必须幂等且快速退出后台续租协程。
	limiter.Close()
	limiter.Close()
}

func TestGatewayLimiterRedisLeasesExpireIndependently(t *testing.T) {
	ctx := context.Background()
	client := gatewayTestRedis(t)
	for _, prefix := range []string{"team:", "apikey:"} {
		t.Run(prefix, func(t *testing.T) {
			a, b := NewGatewayLimiter(client), NewGatewayLimiter(client)
			defer a.Close()
			defer b.Close()
			key := prefix + a.nextMember()
			keys := concurrencyKeys("gw:conc:" + key)
			defer client.Del(ctx, keys...)
			acquire := func(l *GatewayLimiter, want bool) func() {
				t.Helper()
				release, ok, err := l.AcquireConcurrency(ctx, key, 2)
				if err != nil || ok != want {
					t.Fatalf("acquire=%v want=%v err=%v", ok, want, err)
				}
				return release
			}
			releaseA := acquire(a, true)
			id, err := client.ZRange(ctx, keys[1], 0, -1).Result()
			if err != nil || len(id) != 1 {
				t.Fatalf("A 的租约=%v err=%v", id, err)
			}
			releaseB := acquire(b, true)
			acquire(b, false)

			// A 失联。用已过期时间代替等待 5 分钟，B 的续租不能保活 A 的槽位。
			if err := client.ZAddXX(ctx, keys[1], redis.Z{Member: id[0], Score: 1}).Err(); err != nil {
				t.Fatal(err)
			}
			b.renewActiveKeys()
			if count, err := client.Get(ctx, keys[0]).Int(); err != nil || count != 1 {
				t.Fatalf("应只剩 B 的租约: count=%d err=%v", count, err)
			}
			releaseC := acquire(b, true)
			a.renewActiveKeys()
			if n, err := client.ZCard(ctx, keys[1]).Result(); err != nil || n != 2 {
				t.Fatalf("迟到的续租不应复活 A: count=%d err=%v", n, err)
			}
			releaseA()
			acquire(b, false)
			releaseB()
			releaseC()
			if n, err := client.Exists(ctx, keys...).Result(); err != nil || n != 0 {
				t.Fatalf("释放后残余键=%d err=%v", n, err)
			}
		})
	}
}

func TestGatewayLimiterRedisRollingUpgrade(t *testing.T) {
	ctx := context.Background()
	client := gatewayTestRedis(t)
	limiter := NewGatewayLimiter(client)
	defer limiter.Close()
	key := "team:" + limiter.nextMember()
	keys := concurrencyKeys("gw:conc:" + key)
	defer client.Del(ctx, keys...)
	// 旧实例只维护整数键，和新实例共享上限。
	if err := client.Set(ctx, keys[0], 1, 5*time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	release, ok, err := limiter.AcquireConcurrency(ctx, key, 2)
	if err != nil || !ok {
		t.Fatalf("旧版已持一槽，新版应能再取一槽: %v %v", ok, err)
	}
	if n, err := client.Incr(ctx, keys[0]).Result(); err != nil || n != 3 {
		t.Fatalf("旧版 INCR 应识别到超限: %d %v", n, err)
	}
	if err := client.Decr(ctx, keys[0]).Err(); err != nil {
		t.Fatal(err)
	}
	limiter.renewActiveKeys()
	if _, ok, err := limiter.AcquireConcurrency(ctx, key, 2); err != nil || ok {
		t.Fatalf("混版续租后不应超发: %v %v", ok, err)
	}
	release()
	if n, err := client.Decr(ctx, keys[0]).Result(); err != nil || n != 0 {
		t.Fatalf("新版释放时应保留旧槽，旧版释放后应为 0: %d %v", n, err)
	}
}

func TestGatewayLimiterRedisRenewalBatches(t *testing.T) {
	ctx := context.Background()
	client := gatewayTestRedis(t)
	limiter := NewGatewayLimiter(client)
	defer limiter.Close()
	keys := concurrencyKeys("gw:conc:batch:" + limiter.nextMember())
	defer client.Del(ctx, keys...)
	now, err := client.Time(ctx).Result()
	if err != nil {
		t.Fatal(err)
	}
	const n = 257
	var leases []redis.Z
	for range n {
		member := limiter.nextMember()
		leases = append(leases, redis.Z{Member: member, Score: float64(now.Add(time.Minute).UnixMilli())})
		limiter.trackActiveConcurrencyKey(keys[0], member)
	}
	if err := client.ZAdd(ctx, keys[1], leases...).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.Set(ctx, keys[0], n, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	limiter.renewActiveKeys()
	threshold := fmt.Sprint(now.Add(4 * time.Minute).UnixMilli())
	if count, err := client.ZCount(ctx, keys[1], threshold, "+inf").Result(); err != nil || count != n {
		t.Fatalf("应分批续租所有活跃成员: count=%d err=%v", count, err)
	}
}
