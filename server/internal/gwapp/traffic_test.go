package gwapp

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/gatewaystats"
)

func TestTrafficConfig(t *testing.T) {
	for _, name := range []string{
		"GATEWAY_GLOBAL_CONCURRENCY", "GATEWAY_QUEUE_LIMIT", "GATEWAY_QUEUE_TIMEOUT_SEC",
		"GATEWAY_EGRESS_MBPS", "GATEWAY_EGRESS_PAUSE_PCT", "GATEWAY_EGRESS_RESUME_PCT",
		"GATEWAY_EGRESS_INTERFACE", "GATEWAY_STATS_FILE", "GATEWAY_ADMISSION_STEP",
	} {
		t.Setenv(name, "")
	}
	cfg, err := loadTrafficConfig()
	if err != nil || cfg.Limit != 500 || cfg.RampStep != 28 || cfg.QueueLimit != 500 || cfg.Wait != 125*time.Second ||
		cfg.CapacityMbps != 14 || cfg.PauseMbps != 12.6 || cfg.ResumeMbps != 11.2 || cfg.Interface != "" {
		t.Fatalf("unexpected defaults: %+v %v", cfg, err)
	}
	for name, value := range map[string]string{
		"GATEWAY_GLOBAL_CONCURRENCY": "0", "GATEWAY_QUEUE_LIMIT": "-1", "GATEWAY_QUEUE_TIMEOUT_SEC": "9223372036854775807",
		"GATEWAY_EGRESS_MBPS": "NaN", "GATEWAY_EGRESS_PAUSE_PCT": "101", "GATEWAY_EGRESS_RESUME_PCT": "90",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			if _, err := loadTrafficConfig(); err == nil {
				t.Fatalf("accepted %s=%s", name, value)
			}
		})
	}
	t.Setenv("GATEWAY_EGRESS_MBPS", "0")
	t.Setenv("GATEWAY_QUEUE_LIMIT", "0")
	if cfg, err := loadTrafficConfig(); err != nil || cfg.QueueLimit != 0 || cfg.CapacityMbps != 0 {
		t.Fatal("应能独立关闭排队和带宽保护")
	}
}

func TestEgressSampleHysteresisAndCounterReset(t *testing.T) {
	dir := t.TempDir()
	cfg := TrafficConfig{
		NetDir: dir, Interface: "auto", CapacityMbps: 14, PauseMbps: 12.6, ResumeMbps: 11.2,
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("route", "Iface Destination Gateway Flags RefCnt Use Metric Mask\n"+
		"docker0 00000000 0 0001 0 0 0 0000FFFF\n"+
		"down 00000000 0 0000 0 0 0 00000000\n"+
		"eth0 00000000 0 0003 0 0 100 00000000\n"+
		"ens3 00000000 0 0003 0 0 10 00000000\n")
	var m egressMeter
	now := time.Unix(100, 0)
	check := func(total int64, expected float64, paused bool) {
		t.Helper()
		now = now.Add(250 * time.Millisecond)
		write("dev", fmt.Sprintf("eth0: 0 0 0 0 0 0 0 0 42\n ens3: 9999 1 0 0 0 0 0 0 %d 9\n", total))
		rate, err := m.sample(cfg, now)
		if err != nil || paused != m.paused || (expected < 0) != (rate == nil) || rate != nil && math.Abs(*rate-expected) > 1e-6 {
			t.Fatalf("total=%d rate=%v paused=%t err=%v", total, rate, m.paused, err)
		}
	}
	check(0, -1, false)
	check(393750, 12.6, true)
	check(750000, 12, true)
	check(1093750, 11.2, true)
	check(1450000, 11.2, false)
	check(2, -1, false)
	check(437502, 14, true)
	write("dev", "ens3: bad")
	if value, err := m.sample(cfg, now.Add(time.Second)); value != nil || err == nil || m.paused {
		t.Fatal("无效采样不能伪造空闲，也不能永久阻塞队列")
	}
	cfg.CapacityMbps = 0
	check(1, -1, false)
	check(437501, 14, false)
	write("route", "")
	if _, err := defaultInterface(dir); err == nil {
		t.Fatal("无默认路由时不能猜测公网网卡")
	}
	cfg.Interface = "ens3"
	check(875001, 14, false)
}

func TestTrafficMonitorPublishesAndControlsAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		cfg := TrafficConfig{
			NetDir: dir, Interface: "eth0", CapacityMbps: 14, PauseMbps: 12.6, ResumeMbps: 11.2,
			Limit: 2, QueueLimit: 1, Wait: 10 * time.Second, StatsFile: filepath.Join(dir, "current.json"),
		}
		tx := func(n int) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "dev"), []byte(fmt.Sprintf("eth0: 0 0 0 0 0 0 0 0 %d", n)), 0600); err != nil {
				t.Fatal(err)
			}
		}
		tx(0)
		gate := NewAdmission(nil, cfg.Limit, cfg.QueueLimit, cfg.Wait)
		defer gate.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var metrics StreamMetrics
		metrics.first(time.Now(), 350*time.Millisecond)
		StartTrafficMonitor(ctx, cfg, gate, &metrics, slog.New(slog.DiscardHandler))
		synctest.Wait()
		for i := 1; i <= 4; i++ {
			tx(i * 437500)
			time.Sleep(250 * time.Millisecond)
			synctest.Wait()
		}
		s, err := gatewaystats.Read(cfg.StatsFile)
		if err != nil || !s.Paused || s.EgressMbps == nil || *s.EgressMbps != 14 || s.TTFTP95Ms != 350 || s.Limit != cfg.Limit || s.QueueLimit != 1 {
			t.Fatalf("unexpected snapshot: %+v %v", s, err)
		}
		w := enterAdmission(gate, ctx)
		checkAdmissionStats(t, gate, 0, 1, 0, 0)
		time.Sleep(time.Second)
		free := checkAdmission(t, w, true, nil)
		defer free()
		s, err = gatewaystats.Read(cfg.StatsFile)
		if err != nil || s.Paused || s.Active != 1 || s.Queued != 0 || s.EgressMbps == nil || *s.EgressMbps != 0 {
			t.Fatalf("expected resumed gateway: %+v %v", s, err)
		}
	})
}
