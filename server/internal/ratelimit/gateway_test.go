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
	aFirst, bFirst := a.nextRPMMember(), b.nextRPMMember()
	if aFirst == bFirst || aFirst == a.nextRPMMember() || bFirst == b.nextRPMMember() {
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

func TestGatewayLimiterRedisTMPScript(t *testing.T) {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过 Redis TPM 测试")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	opts.DB = 15
	client := redis.NewClient(opts)
	defer client.Close()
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
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过 Redis 并发槽测试")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	opts.DB = 15
	client := redis.NewClient(opts)
	defer client.Close()
	ctx := context.Background()
	key := "gw:conc:redis-conc"
	_ = client.Del(ctx, key).Err()
	limiter := NewGatewayLimiter(client)
	release, ok, err := limiter.AcquireConcurrency(ctx, "redis-conc", 1)
	if err != nil || !ok {
		t.Fatalf("首个 Redis 并发槽应获得: %v %v", ok, err)
	}
	if _, ok, _ := limiter.AcquireConcurrency(ctx, "redis-conc", 1); ok {
		t.Fatal("超过 Redis 并发上限应拒绝")
	}
	release()
	release() // 幂等释放不应把计数压到负数。
	release2, ok, err := limiter.AcquireConcurrency(ctx, "redis-conc", 1)
	if err != nil || !ok {
		t.Fatalf("释放后应可再次获得: %v %v", ok, err)
	}
	release2()
}

func TestGatewayLimiterRedisConcurrencyRenewsActiveLease(t *testing.T) {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过 Redis 并发槽续租测试")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	opts.DB = 15
	client := redis.NewClient(opts)
	defer client.Close()
	ctx := context.Background()
	limiter := NewGatewayLimiter(client)
	defer limiter.Close()
	key := "redis-renew-" + limiter.nextRPMMember()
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
	limiter.trackActiveConcurrencyKey("gw:conc:team-a")
	limiter.trackActiveConcurrencyKey("gw:conc:team-a")
	limiter.trackActiveConcurrencyKey("gw:conc:team-b")

	limiter.renewMu.Lock()
	if limiter.activeKeys["gw:conc:team-a"] != 2 || limiter.activeKeys["gw:conc:team-b"] != 1 || !limiter.renewStarted {
		limiter.renewMu.Unlock()
		t.Fatalf("unexpected activeKeys state: %+v started=%v", limiter.activeKeys, limiter.renewStarted)
	}
	limiter.renewMu.Unlock()

	limiter.untrackActiveConcurrencyKey("gw:conc:team-a")
	limiter.untrackActiveConcurrencyKey("gw:conc:team-a")
	limiter.untrackActiveConcurrencyKey("gw:conc:team-b")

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
