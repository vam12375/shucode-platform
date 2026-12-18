package gwapp

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/gatewaystats"
)

type TrafficConfig struct {
	Limit, QueueLimit, RampStep         int
	Wait                                time.Duration
	CapacityMbps, PauseMbps, ResumeMbps float64
	Interface, NetDir, StatsFile        string
}

func loadTrafficConfig() (TrafficConfig, error) {
	var cfg TrafficConfig
	read := func(key string, fallback, min, max int64) (int, error) {
		n, err := readNonNegativeIntEnv(key, fallback)
		if err != nil || n < min || n > max {
			return 0, fmt.Errorf("%s 必须在 %d 至 %d 之间", key, min, max)
		}
		return int(n), nil
	}
	var err error
	if cfg.Limit, err = read("GATEWAY_GLOBAL_CONCURRENCY", 500, 1, 1000000); err != nil {
		return cfg, err
	}
	if cfg.QueueLimit, err = read("GATEWAY_QUEUE_LIMIT", 500, 0, 1000000); err != nil {
		return cfg, err
	}
	wait, err := read("GATEWAY_QUEUE_TIMEOUT_SEC", 125, 1, 3600)
	if err != nil {
		return cfg, err
	}
	cfg.Wait = time.Duration(wait) * time.Second
	capacity, err := read("GATEWAY_EGRESS_MBPS", 14, 0, 1000000)
	if err != nil {
		return cfg, err
	}
	high, err := read("GATEWAY_EGRESS_PAUSE_PCT", 90, 2, 100)
	if err != nil {
		return cfg, err
	}
	low, err := read("GATEWAY_EGRESS_RESUME_PCT", 80, 1, int64(high-1))
	if err != nil {
		return cfg, err
	}
	if cfg.RampStep, err = read("GATEWAY_ADMISSION_STEP", int64(capacity*2), 0, 2000000); err != nil {
		return cfg, err
	}
	cfg.CapacityMbps = float64(capacity)
	cfg.PauseMbps = float64(capacity*high) / 100
	cfg.ResumeMbps = float64(capacity*low) / 100
	cfg.Interface = strings.TrimSpace(os.Getenv("GATEWAY_EGRESS_INTERFACE"))
	cfg.NetDir = strings.TrimSpace(os.Getenv("GATEWAY_NET_DIR"))
	if cfg.NetDir == "" {
		cfg.NetDir = "/proc/net"
	}
	cfg.StatsFile = strings.TrimSpace(os.Getenv("GATEWAY_STATS_FILE"))
	return cfg, nil
}

// 容器自己的 eth0 包含网关与反代、数据库间的通信。生产读取宿主机默认路由的出口，
// 多出口或策略路由部署可明确指定网卡。没有可信数据时不能把未知速率报成 0。
func defaultInterface(dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "route"))
	if err != nil {
		return "", err
	}
	var name string
	var best uint64
	for line := range bytes.Lines(raw) {
		fields := bytes.Fields(line)
		if len(fields) < 8 || string(fields[1]) != "00000000" || string(fields[7]) != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(string(fields[3]), 16, 32)
		if err != nil || flags&1 == 0 {
			continue
		}
		metric, err := strconv.ParseUint(string(fields[6]), 10, 32)
		if err == nil && (name == "" || metric < best) {
			name, best = string(fields[0]), metric
		}
	}
	if name == "" {
		return "", fmt.Errorf("未找到默认 IPv4 出口，请指定 GATEWAY_EGRESS_INTERFACE")
	}
	return name, nil
}

func readTX(dir, name string) (uint64, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "dev"))
	if err != nil {
		return 0, err
	}
	for line := range bytes.Lines(raw) {
		iface, counters, ok := bytes.Cut(line, []byte(":"))
		if !ok || string(bytes.TrimSpace(iface)) != name {
			continue
		}
		fields := bytes.Fields(counters)
		if len(fields) < 9 {
			break
		}
		return strconv.ParseUint(string(fields[8]), 10, 64)
	}
	return 0, fmt.Errorf("无法读取出口网卡 %q 的发送字节数", name)
}

type txSample struct {
	at    time.Time
	bytes uint64
}

type egressMeter struct {
	previous, latest txSample
	name             string
	paused           bool
	belowResume      bool
}

func (m *egressMeter) sample(cfg TrafficConfig, now time.Time) (*float64, error) {
	name := cfg.Interface
	var err error
	if name == "auto" {
		name, err = defaultInterface(cfg.NetDir)
	}
	var sent uint64
	if err == nil {
		sent, err = readTX(cfg.NetDir, name)
	}
	if err != nil {
		*m = egressMeter{}
		return nil, err
	}
	cur := txSample{now, sent}
	// 计数器重置、出口切换或进程长时间挂起后重新建立基准，避免无符号差值溢出。
	if m.name != name || sent < m.latest.bytes || !now.After(m.latest.at) || now.Sub(m.latest.at) > 2*time.Second {
		*m = egressMeter{name: name, latest: cur}
		return nil, nil
	}
	start := m.previous
	if start.at.IsZero() {
		start = m.latest
	}
	m.previous, m.latest = m.latest, cur
	mbps := float64(sent-start.bytes) * 8 / 1e6 / now.Sub(start.at).Seconds()
	// 上游短暂抖动也会拉低单次读数，连续两次处于低水位才恢复，避免积压瞬间回灌。
	low := mbps <= cfg.ResumeMbps
	if cfg.CapacityMbps == 0 || (low && m.belowResume) {
		m.paused = false
	} else if mbps >= cfg.PauseMbps {
		m.paused = true
	}
	m.belowResume = low
	return &mbps, nil
}

// 启动时先设首个周期的上限，避免调度采样协程前就放行整个突发波次。
func StartTrafficMonitor(ctx context.Context, cfg TrafficConfig, gate *Admission, streams *StreamMetrics, logger *slog.Logger) {
	if cfg.Interface != "" && cfg.CapacityMbps > 0 {
		gate.updatePressure(false, cfg.RampStep)
	}
	go runTrafficMonitor(ctx, cfg, gate, streams, logger)
}

// runTrafficMonitor 每 250ms 更新带宽保护，每秒发布一次单实例快照。
// 快照不可写不影响准入，网卡不可读时仍执行全局并发上限。
func runTrafficMonitor(ctx context.Context, cfg TrafficConfig, gate *Admission, streams *StreamMetrics, logger *slog.Logger) {
	if cfg.Interface == "" && cfg.StatsFile == "" {
		return
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var meter egressMeter
	var nextWrite time.Time
	var readFailed bool
	var snapshots chan gatewaystats.Snapshot
	if cfg.StatsFile != "" {
		// 共享卷写入可能阻塞。只有一个写入者，积压时跳过快照，不影响带宽采样与准入。
		snapshots = make(chan gatewaystats.Snapshot, 1)
		defer close(snapshots)
		go func() {
			var failed bool
			for s := range snapshots {
				streams.Snapshot(s.SampledAt, &s)
				err := gatewaystats.Write(cfg.StatsFile, s)
				if err != nil && !failed {
					logger.Warn("写入网关监控快照失败", "error", err)
				}
				failed = err != nil
			}
		}()
	}
	for {
		now := time.Now()
		var rate *float64
		if cfg.Interface != "" {
			var err error
			rate, err = meter.sample(cfg, now)
			step := cfg.RampStep
			if err != nil || cfg.CapacityMbps == 0 {
				step = 0
			}
			gate.updatePressure(meter.paused, step)
			if err != nil && !readFailed {
				logger.Warn("出口采样不可用，保留并发保护", "error", err)
			}
			readFailed = err != nil
		}
		if cfg.StatsFile != "" && !now.Before(nextWrite) {
			nextWrite = now.Truncate(time.Second).Add(time.Second)
			s := gatewaystats.Snapshot{
				SampledAt: now.UTC(), Limit: cfg.Limit, QueueLimit: cfg.QueueLimit, WaitSeconds: int(cfg.Wait / time.Second),
				CapacityMbps: cfg.CapacityMbps, PauseMbps: cfg.PauseMbps, ResumeMbps: cfg.ResumeMbps, Paused: meter.paused, EgressMbps: rate,
			}
			s.Active, s.Queued, s.Rejected, s.TimedOut = gate.Stats()
			select {
			case snapshots <- s:
			default:
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
