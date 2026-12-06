package apiapp

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

// 「模型状态」被动监控：只聚合真实请求（usage_records），不做任何主动探测。
// 状态由服务端按阈值判定，前端只负责渲染。

const (
	modelStatusOperationalPct = 95.0
	modelStatusDegradedPct    = 80.0
	modelStatusMinSamples     = 3
	// 进程内短缓存：多人刷新同一窗口时只压一次库。
	modelStatusCacheTTL = 30 * time.Second
	// 合法窗口之外的请求不落库，缓存键天然有界；此处再兜底限制条目数。
	modelStatusCacheMaxEntries = 16
)

// modelStatusWindow 描述一个合法窗口：时长与桶宽共同决定固定的桶数。
type modelStatusWindow struct {
	name          string
	duration      time.Duration
	bucketMinutes int64
}

func (w modelStatusWindow) bucketCount() int {
	return int(w.duration / (time.Duration(w.bucketMinutes) * time.Minute))
}

var modelStatusWindows = map[string]modelStatusWindow{
	"1h":  {name: "1h", duration: time.Hour, bucketMinutes: 5},
	"6h":  {name: "6h", duration: 6 * time.Hour, bucketMinutes: 30},
	"24h": {name: "24h", duration: 24 * time.Hour, bucketMinutes: 60},
	"7d":  {name: "7d", duration: 7 * 24 * time.Hour, bucketMinutes: 360},
}

// computeModelStatus 按冻结阈值判定状态：样本不足 → unknown。
func computeModelStatus(success, errors int64) string {
	total := success + errors
	if total < modelStatusMinSamples {
		return "unknown"
	}
	rate := float64(success) / float64(total) * 100
	switch {
	case rate >= modelStatusOperationalPct:
		return "operational"
	case rate >= modelStatusDegradedPct:
		return "degraded"
	default:
		return "down"
	}
}

// modelStatusRate 无请求时为 nil（JSON null），否则保留两位小数。
func modelStatusRate(success, errors int64) any {
	total := success + errors
	if total == 0 {
		return nil
	}
	return math.Round(float64(success)/float64(total)*10000) / 100
}

func roundedLatency(value *float64) any {
	if value == nil {
		return nil
	}
	return math.Round(*value*10) / 10
}

// modelStatusSnapshot 是缓存内容：一次聚合的只读结果。
// 写入缓存后任何代码都不得再修改；响应构建只读取并生成全新的 gin.H。
type modelStatusSnapshot struct {
	window      modelStatusWindow
	generatedAt time.Time
	since       time.Time
	until       time.Time
	// 模型级桶（不分渠道）；providerBuckets 仅含渠道视图的快照才有值。
	modelBuckets    map[string]map[int64]store.ModelStatusBucket
	providerBuckets map[string]map[string]map[int64]store.ModelStatusBucket
	withProviders   bool
}

type modelStatusEntry struct {
	mu       sync.Mutex // 单键串行回源，避免缓存过期瞬间的并发击穿
	snapshot *modelStatusSnapshot
	expires  time.Time
}

type modelStatusCache struct {
	mu      sync.Mutex
	entries map[string]*modelStatusEntry
}

func newModelStatusCache() *modelStatusCache {
	return &modelStatusCache{entries: map[string]*modelStatusEntry{}}
}

func (cache *modelStatusCache) entry(key string, now time.Time) *modelStatusEntry {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if entry, ok := cache.entries[key]; ok {
		return entry
	}
	if len(cache.entries) >= modelStatusCacheMaxEntries {
		for k, e := range cache.entries {
			if !e.expires.After(now) {
				delete(cache.entries, k)
			}
		}
	}
	entry := &modelStatusEntry{}
	cache.entries[key] = entry
	return entry
}

// load 返回未过期快照，否则回源一次并写回；回源失败不缓存。
func (cache *modelStatusCache) load(key string, now time.Time, fill func() (*modelStatusSnapshot, error)) (*modelStatusSnapshot, error) {
	entry := cache.entry(key, now)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.snapshot != nil && entry.expires.After(now) {
		return entry.snapshot, nil
	}
	snapshot, err := fill()
	if err != nil {
		return nil, err
	}
	entry.snapshot = snapshot
	entry.expires = now.Add(modelStatusCacheTTL)
	return snapshot, nil
}

func bucketStartUnix(t time.Time) int64 { return t.UTC().Unix() }

// buildModelStatusSnapshot 对网格范围执行聚合；渠道视图额外按 provider 分组再查一次。
func buildModelStatusSnapshot(ctx context.Context, deps *Deps, window modelStatusWindow, now time.Time, withProviders bool) (*modelStatusSnapshot, error) {
	// 桶按 Unix epoch 对齐；网格以包含 now 的桶为最后一格，向前取固定桶数，空桶由响应层补齐。
	width := time.Duration(window.bucketMinutes) * time.Minute
	lastStart := time.Unix(now.UTC().Unix()-now.UTC().Unix()%int64(width/time.Second), 0).UTC()
	since := lastStart.Add(-time.Duration(window.bucketCount()-1) * width)
	until := lastStart.Add(width)

	snapshot := &modelStatusSnapshot{window: window, generatedAt: now.UTC(), since: since, until: until,
		modelBuckets: map[string]map[int64]store.ModelStatusBucket{}, withProviders: withProviders}
	rows, err := deps.Store.AggregateModelStatus(ctx, store.ModelStatusFilter{Since: since, Until: until, BucketMinutes: window.bucketMinutes})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		byTime := snapshot.modelBuckets[row.ModelID]
		if byTime == nil {
			byTime = map[int64]store.ModelStatusBucket{}
			snapshot.modelBuckets[row.ModelID] = byTime
		}
		byTime[bucketStartUnix(row.BucketStart)] = row
	}
	if !withProviders {
		return snapshot, nil
	}
	snapshot.providerBuckets = map[string]map[string]map[int64]store.ModelStatusBucket{}
	providerRows, err := deps.Store.AggregateModelStatus(ctx, store.ModelStatusFilter{Since: since, Until: until, BucketMinutes: window.bucketMinutes, ByProvider: true})
	if err != nil {
		return nil, err
	}
	for _, row := range providerRows {
		if row.ProviderID == "" {
			// 无渠道归属（回落网关环境变量上游或渠道已删除）的流量只进模型级汇总。
			continue
		}
		byProvider := snapshot.providerBuckets[row.ModelID]
		if byProvider == nil {
			byProvider = map[string]map[int64]store.ModelStatusBucket{}
			snapshot.providerBuckets[row.ModelID] = byProvider
		}
		byTime := byProvider[row.ProviderID]
		if byTime == nil {
			byTime = map[int64]store.ModelStatusBucket{}
			byProvider[row.ProviderID] = byTime
		}
		byTime[bucketStartUnix(row.BucketStart)] = row
	}
	return snapshot, nil
}

// modelStatusSeries 把稀疏桶补成固定条数的连续序列，并汇总整窗口读数。
type modelStatusSeries struct {
	buckets         []gin.H
	success, errors int64
	p50LatencyMs    *float64
	p95LatencyMs    *float64
	bucketP50       []weightedValue
	bucketP95       []weightedValue
}

type weightedValue struct {
	value  float64
	weight int64
}

// weightedQuantile 按权重取分位：窗口级延迟由各桶分位按成功请求数加权近似得到。
// 存储端口只提供桶级分位，无法在不新增接口的前提下得到精确的整窗口分位。
func weightedQuantile(values []weightedValue, q float64) *float64 {
	var total int64
	for _, item := range values {
		total += item.weight
	}
	if total == 0 {
		return nil
	}
	sorted := append([]weightedValue(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].value < sorted[j].value })
	threshold := q * float64(total)
	var cumulative float64
	for _, item := range sorted {
		cumulative += float64(item.weight)
		if cumulative >= threshold {
			value := item.value
			return &value
		}
	}
	value := sorted[len(sorted)-1].value
	return &value
}

func buildModelStatusSeries(snapshot *modelStatusSnapshot, byTime map[int64]store.ModelStatusBucket) modelStatusSeries {
	width := time.Duration(snapshot.window.bucketMinutes) * time.Minute
	series := modelStatusSeries{buckets: make([]gin.H, 0, snapshot.window.bucketCount())}
	for i := 0; i < snapshot.window.bucketCount(); i++ {
		start := snapshot.since.Add(time.Duration(i) * width)
		row, ok := byTime[start.Unix()]
		if !ok {
			series.buckets = append(series.buckets, gin.H{"start": isoString(start), "status": "unknown", "requests": int64(0),
				"errors": int64(0), "successRate": nil, "p50LatencyMs": nil})
			continue
		}
		series.success += row.Success
		series.errors += row.Errors
		if row.P50LatencyMs != nil && row.Success > 0 {
			series.bucketP50 = append(series.bucketP50, weightedValue{*row.P50LatencyMs, row.Success})
		}
		if row.P95LatencyMs != nil && row.Success > 0 {
			series.bucketP95 = append(series.bucketP95, weightedValue{*row.P95LatencyMs, row.Success})
		}
		series.buckets = append(series.buckets, gin.H{"start": isoString(start), "status": computeModelStatus(row.Success, row.Errors),
			"requests": row.Success + row.Errors, "errors": row.Errors,
			"successRate": modelStatusRate(row.Success, row.Errors), "p50LatencyMs": roundedLatency(row.P50LatencyMs)})
	}
	series.p50LatencyMs = weightedQuantile(series.bucketP50, 0.50)
	series.p95LatencyMs = weightedQuantile(series.bucketP95, 0.95)
	return series
}

// visibleConsoleModels 返回当前用户在「可用模型」目录中可见的模型。
// 非 root 受团队模型白名单约束；root 看到全部（includeDisabled 控制是否含停用）。
// /models 与 /model-status 共用，保证两处目录一致。
func visibleConsoleModels(c *gin.Context, deps *Deps, user *store.UserRecord, includeDisabled bool) ([]store.PlatformModelRecord, bool) {
	var policy *store.TeamPolicyRecord
	if user.Role != store.RoleRoot {
		membership, ok := selectedTeam(c, deps, false)
		if !ok {
			return nil, false
		}
		var err error
		policy, err = deps.Store.GetTeamPolicy(c.Request.Context(), membership.Team.ID)
		if err != nil {
			internalError(c, deps, err)
			return nil, false
		}
	}
	models, err := deps.Store.ListModels(c.Request.Context(), includeDisabled)
	if err != nil {
		internalError(c, deps, err)
		return nil, false
	}
	if user.Role == store.RoleRoot {
		return models, true
	}
	visible := make([]store.PlatformModelRecord, 0, len(models))
	for i := range models {
		if store.TeamModelAllowed(policy, models[i].ModelID) {
			visible = append(visible, models[i])
		}
	}
	return visible, true
}

func registerModelStatusRoutes(router *gin.Engine, deps *Deps) {
	group := router.Group("/console/api")
	cache := newModelStatusCache()

	group.GET("/model-status", func(c *gin.Context) {
		ctx := c.Request.Context()
		user, ok := requireConsoleUser(ctx, deps, c)
		if !ok {
			return
		}
		windowName := c.Query("window")
		if windowName == "" {
			windowName = "24h"
		}
		window, valid := modelStatusWindows[windowName]
		if !valid {
			c.JSON(400, fail(400, "window 不合法，可选 1h、6h、24h、7d"))
			return
		}
		// 渠道视图只给平台管理员；普通用户的响应里不得出现任何渠道相关键。
		withProviders := user.Role == store.RoleRoot

		models, ok := visibleConsoleModels(c, deps, user, false)
		if !ok {
			return
		}
		now := deps.Now().UTC()
		key := window.name + "|providers=" + map[bool]string{true: "1", false: "0"}[withProviders]
		snapshot, err := cache.load(key, now, func() (*modelStatusSnapshot, error) {
			return buildModelStatusSnapshot(ctx, deps, window, now, withProviders)
		})
		if err != nil {
			internalError(c, deps, err)
			return
		}

		// 渠道名称与已配置路由只给 root；仅用于展示，不下发 baseURL、密钥提示等任何配置。
		providerNames := map[string]string{}
		configuredProviders := map[string][]string{}
		if withProviders {
			providers, err := deps.Store.ListUpstreamProviders(ctx, true)
			if err != nil {
				internalError(c, deps, err)
				return
			}
			for _, provider := range providers {
				providerNames[provider.ID] = provider.Name
			}
			routes, err := deps.Store.ListUpstreamRoutes(ctx, "", false)
			if err != nil {
				internalError(c, deps, err)
				return
			}
			for _, route := range routes {
				configuredProviders[route.ModelID] = append(configuredProviders[route.ModelID], route.ProviderID)
				if _, known := providerNames[route.ProviderID]; !known {
					providerNames[route.ProviderID] = route.ProviderName
				}
			}
		}

		rows := make([]gin.H, 0, len(models))
		for i := range models {
			model := &models[i]
			series := buildModelStatusSeries(snapshot, snapshot.modelBuckets[model.ModelID])
			row := gin.H{
				"modelId": model.ModelID, "displayName": store.ModelDisplayName(model.ModelID, model.DisplayName),
				"status": computeModelStatus(series.success, series.errors), "successRate": modelStatusRate(series.success, series.errors),
				"requests": series.success + series.errors, "errors": series.errors,
				"p50LatencyMs": roundedLatency(series.p50LatencyMs), "p95LatencyMs": roundedLatency(series.p95LatencyMs),
				"buckets": series.buckets,
			}
			if withProviders {
				providerRows := []gin.H{}
				seen := map[string]bool{}
				ids := []string{}
				for providerID := range snapshot.providerBuckets[model.ModelID] {
					seen[providerID] = true
					ids = append(ids, providerID)
				}
				for _, providerID := range configuredProviders[model.ModelID] {
					if !seen[providerID] {
						seen[providerID] = true
						ids = append(ids, providerID)
					}
				}
				sort.Strings(ids)
				for _, providerID := range ids {
					providerSeries := buildModelStatusSeries(snapshot, snapshot.providerBuckets[model.ModelID][providerID])
					name := providerNames[providerID]
					if name == "" {
						name = "已删除渠道"
					}
					providerRows = append(providerRows, gin.H{
						"providerId": providerID, "providerName": name,
						"status": computeModelStatus(providerSeries.success, providerSeries.errors), "successRate": modelStatusRate(providerSeries.success, providerSeries.errors),
						"requests": providerSeries.success + providerSeries.errors, "errors": providerSeries.errors,
						"p50LatencyMs": roundedLatency(providerSeries.p50LatencyMs), "buckets": providerSeries.buckets,
					})
				}
				row["providers"] = providerRows
			}
			rows = append(rows, row)
		}

		c.JSON(200, okData(gin.H{
			"window": window.name, "bucketMinutes": window.bucketMinutes,
			"generatedAt": isoString(snapshot.generatedAt), "since": isoString(snapshot.since), "until": isoString(snapshot.until),
			"thresholds": gin.H{"operational": int(modelStatusOperationalPct), "degraded": int(modelStatusDegradedPct), "minSamples": modelStatusMinSamples},
			"models":     rows,
		}))
	})
}
