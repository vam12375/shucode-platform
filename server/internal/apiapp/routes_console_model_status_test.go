package apiapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestComputeModelStatusThresholds(t *testing.T) {
	// 样本数小于 minSamples 一律 unknown，不论成功率；95% 与 80% 为含边界阈值。
	cases := []struct {
		success, errors int64
		want            string
	}{
		{0, 0, "unknown"},
		{2, 0, "unknown"},
		{1, 1, "unknown"},
		{3, 0, "operational"},
		{19, 1, "operational"},
		{94, 6, "degraded"},
		{4, 1, "degraded"},
		{79, 21, "down"},
		{0, 3, "down"},
	}
	for _, c := range cases {
		if got := computeModelStatus(c.success, c.errors); got != c.want {
			t.Errorf("computeModelStatus(%d,%d)=%s，期望 %s", c.success, c.errors, got, c.want)
		}
	}
}

func TestModelStatusWindowsHaveFixedBucketCounts(t *testing.T) {
	want := map[string]struct {
		minutes int64
		count   int
	}{"1h": {5, 12}, "6h": {30, 12}, "24h": {60, 24}, "7d": {360, 28}}
	for name, expected := range want {
		window, ok := modelStatusWindows[name]
		if !ok || window.bucketMinutes != expected.minutes || window.bucketCount() != expected.count {
			t.Errorf("窗口 %s 不符: %+v", name, window)
		}
	}
	if len(modelStatusWindows) != len(want) {
		t.Errorf("窗口集合应只有 4 个: %d", len(modelStatusWindows))
	}
}

// modelStatusFixture 固定 deps.Now，使桶边界可预期；会话在固定时钟前已登录，不受影响。
func modelStatusFixture(t *testing.T) (*tenantFixture, time.Time) {
	t.Helper()
	f := newTenantFixture(t)
	// 取整点后 30 分钟：任何 5/30/60 分钟桶内的相邻几分钟记录都落在同一个桶。
	now := time.Now().UTC().Truncate(time.Hour).Add(30 * time.Minute)
	f.deps.Now = func() time.Time { return now }
	return f, now
}

func seedStatusModel(t *testing.T, f *tenantFixture, modelID, displayName string) {
	t.Helper()
	enabled := true
	if _, err := f.store.UpsertModel(context.Background(), store.UpsertModelInput{
		ModelID: modelID, DisplayName: displayName, InputPricePerMtok: "1", OutputPricePerMtok: "2", Enabled: &enabled,
	}); err != nil {
		t.Fatal(err)
	}
}

func insertStatusUsage(t *testing.T, f *tenantFixture, model, provider string, status store.UsageStatus, errorType string, latency int64, at time.Time) {
	t.Helper()
	id := uuid.NewString()
	record := store.UsageRecord{
		ID: id, RequestID: id, TeamID: f.team.ID, UserID: f.member.ID, Model: model, UpstreamModel: model,
		ProviderID: provider, Status: status, ErrorType: errorType, CreatedAt: at,
	}
	if status == store.UsageStatusOk {
		record.LatencyMs = &latency
	}
	if err := f.store.InsertUsage(context.Background(), record); err != nil {
		t.Fatal(err)
	}
}

func statusModels(t *testing.T, body string) (map[string]any, map[string]map[string]any) {
	t.Helper()
	var envelope struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil || envelope.Code != 0 {
		t.Fatalf("响应不合法: %v %s", err, body)
	}
	byID := map[string]map[string]any{}
	for _, item := range envelope.Data["models"].([]any) {
		row := item.(map[string]any)
		byID[row["modelId"].(string)] = row
	}
	return envelope.Data, byID
}

func TestModelStatusRejectsInvalidWindowAndRequiresLogin(t *testing.T) {
	f, _ := modelStatusFixture(t)
	for _, window := range []string{"2h", "30d", "abc", "1H", "24h%20"} {
		rec := f.do("GET", "/console/api/model-status?window="+window, f.memberCookie, "")
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "window 不合法") {
			t.Errorf("window=%s 应 400: %d %s", window, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do("GET", "/console/api/model-status", "", ""); rec.Code != 401 {
		t.Errorf("未登录应 401: %d", rec.Code)
	}
	// 缺省窗口为 24h。
	rec := f.do("GET", "/console/api/model-status", f.memberCookie, "")
	if rec.Code != 200 {
		t.Fatalf("默认窗口失败: %d %s", rec.Code, rec.Body.String())
	}
	data, _ := statusModels(t, rec.Body.String())
	if data["window"] != "24h" || data["bucketMinutes"] != float64(60) {
		t.Fatalf("默认窗口应为 24h/60: %+v", data)
	}
}

func TestModelStatusAggregatesStatusesAndFillsEmptyBuckets(t *testing.T) {
	f, now := modelStatusFixture(t)
	seedStatusModel(t, f, "ms-ok", "稳定模型")
	seedStatusModel(t, f, "ms-degraded", "降级模型")
	seedStatusModel(t, f, "ms-down", "异常模型")
	seedStatusModel(t, f, "ms-idle", "无流量模型")
	seedStatusModel(t, f, "ms-sparse", "样本不足模型")

	at := now.Add(-2 * time.Minute)
	for i, latency := range []int64{100, 200, 300} {
		insertStatusUsage(t, f, "ms-ok", "", store.UsageStatusOk, "", latency, at.Add(-time.Duration(i)*time.Second))
	}
	// 降级：4 成功 1 渠道错误 = 80%；客户端中断与参数类错误不进分母。
	for i := 0; i < 4; i++ {
		insertStatusUsage(t, f, "ms-degraded", "", store.UsageStatusOk, "", 50, at)
	}
	insertStatusUsage(t, f, "ms-degraded", "", store.UsageStatusError, "upstream_500", 0, at)
	insertStatusUsage(t, f, "ms-degraded", "", store.UsageStatusAborted, "client_aborted", 0, at)
	for i := 0; i < 5; i++ {
		insertStatusUsage(t, f, "ms-degraded", "", store.UsageStatusError, "upstream_400", 0, at)
	}
	// 异常：1 成功 4 失败 = 20%。
	insertStatusUsage(t, f, "ms-down", "", store.UsageStatusOk, "", 10, at)
	for i := 0; i < 4; i++ {
		insertStatusUsage(t, f, "ms-down", "", store.UsageStatusError, "upstream_503", 0, at)
	}
	// 样本不足：2 条。
	insertStatusUsage(t, f, "ms-sparse", "", store.UsageStatusOk, "", 10, at)
	insertStatusUsage(t, f, "ms-sparse", "", store.UsageStatusOk, "", 10, at)

	rec := f.do("GET", "/console/api/model-status?window=1h", f.memberCookie, "")
	if rec.Code != 200 {
		t.Fatalf("查询失败: %d %s", rec.Code, rec.Body.String())
	}
	data, models := statusModels(t, rec.Body.String())
	if data["window"] != "1h" || data["bucketMinutes"] != float64(5) {
		t.Fatalf("窗口元信息不符: %+v", data)
	}
	thresholds := data["thresholds"].(map[string]any)
	if thresholds["operational"] != float64(95) || thresholds["degraded"] != float64(80) || thresholds["minSamples"] != float64(3) {
		t.Fatalf("阈值不符: %+v", thresholds)
	}
	until, err1 := time.Parse(time.RFC3339Nano, data["until"].(string))
	since, err2 := time.Parse(time.RFC3339Nano, data["since"].(string))
	if err1 != nil || err2 != nil || until.Sub(since) != time.Hour {
		t.Fatalf("since/until 应为 ISO UTC 且跨度 1h: %v %v %+v", err1, err2, data)
	}

	expect := map[string]struct {
		status   string
		requests float64
		errors   float64
	}{
		"ms-ok": {"operational", 3, 0}, "ms-degraded": {"degraded", 5, 1},
		"ms-down": {"down", 5, 4}, "ms-idle": {"unknown", 0, 0}, "ms-sparse": {"unknown", 2, 0},
	}
	for id, want := range expect {
		row, ok := models[id]
		if !ok {
			t.Fatalf("缺少模型 %s（无流量模型也必须返回）", id)
		}
		if row["status"] != want.status || row["requests"] != want.requests || row["errors"] != want.errors {
			t.Errorf("%s 不符: %+v，期望 %+v", id, row, want)
		}
		buckets := row["buckets"].([]any)
		if len(buckets) != 12 {
			t.Fatalf("%s 桶数应固定为 12（含空桶）: %d", id, len(buckets))
		}
		// 桶连续、间隔 5 分钟；非空桶数量不超过 1。
		var previous time.Time
		nonEmpty := 0
		for i, item := range buckets {
			bucket := item.(map[string]any)
			start, err := time.Parse(time.RFC3339Nano, bucket["start"].(string))
			if err != nil {
				t.Fatalf("桶起点不是 ISO: %v", err)
			}
			if i > 0 && start.Sub(previous) != 5*time.Minute {
				t.Fatalf("%s 桶不连续: %s -> %s", id, previous, start)
			}
			previous = start
			if bucket["requests"].(float64) > 0 {
				nonEmpty++
			} else if bucket["status"] != "unknown" || bucket["successRate"] != nil || bucket["p50LatencyMs"] != nil {
				t.Fatalf("空桶应为 unknown 且无读数: %+v", bucket)
			}
		}
		if want.requests > 0 && nonEmpty != 1 {
			t.Errorf("%s 记录同处一个桶，非空桶数应为 1: %d", id, nonEmpty)
		}
	}
	if models["ms-idle"]["successRate"] != nil || models["ms-idle"]["p50LatencyMs"] != nil {
		t.Errorf("无流量模型的成功率/延迟应为 null: %+v", models["ms-idle"])
	}
	if models["ms-ok"]["successRate"] != float64(100) || models["ms-ok"]["p50LatencyMs"] != float64(200) {
		t.Errorf("ms-ok 读数不符: %+v", models["ms-ok"])
	}
	if models["ms-degraded"]["successRate"] != float64(80) {
		t.Errorf("ms-degraded 成功率应为 80: %+v", models["ms-degraded"])
	}
	if models["ms-ok"]["displayName"] != "稳定模型" {
		t.Errorf("应复用目录显示名: %+v", models["ms-ok"])
	}
}

func TestModelStatusHidesProviderDataFromNonRoot(t *testing.T) {
	f, now := modelStatusFixture(t)
	providerID := seedProbeModel(t, f)
	insertStatusUsage(t, f, "probe-model", providerID, store.UsageStatusOk, "", 120, now.Add(-time.Minute))

	// 普通用户（团队成员与团队管理员）：响应里不得出现任何渠道相关内容。
	for name, cookie := range map[string]string{"member": f.memberCookie, "admin": f.adminCookie} {
		rec := f.do("GET", "/console/api/model-status?window=24h", cookie, "")
		if rec.Code != 200 {
			t.Fatalf("%s 查询失败: %d %s", name, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, forbidden := range []string{"providers", "providerId", "providerName", "probe-provider", "baseURL", "baseUrl", "apiKey", "keyHint", f.upstream.URL, providerID} {
			if strings.Contains(body, forbidden) {
				t.Errorf("%s 响应不应包含 %q: %s", name, forbidden, body)
			}
		}
		_, models := statusModels(t, body)
		if _, exists := models["probe-model"]["providers"]; exists {
			t.Errorf("%s 的模型行不应有 providers 键", name)
		}
		if models["probe-model"]["requests"] != float64(1) {
			t.Errorf("%s 仍应看到模型级汇总: %+v", name, models["probe-model"])
		}
	}

	// root：带渠道视图，且不泄露 baseURL、密钥。
	rec := f.do("GET", "/console/api/model-status?window=24h", f.rootCookie, "")
	if rec.Code != 200 {
		t.Fatalf("root 查询失败: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, forbidden := range []string{f.upstream.URL, "sk-probe-secret", "baseURL", "apiKey", "keyHint"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("root 响应也不应含 %q: %s", forbidden, body)
		}
	}
	_, models := statusModels(t, body)
	providers, ok := models["probe-model"]["providers"].([]any)
	if !ok || len(providers) != 1 {
		t.Fatalf("root 应得到 1 个渠道: %+v", models["probe-model"])
	}
	provider := providers[0].(map[string]any)
	if provider["providerId"] != providerID || provider["providerName"] != "probe-provider" || provider["requests"] != float64(1) ||
		len(provider["buckets"].([]any)) != 24 {
		t.Fatalf("渠道行不符: %+v", provider)
	}
}

func TestModelStatusFollowsTeamModelPolicy(t *testing.T) {
	f, now := modelStatusFixture(t)
	seedStatusModel(t, f, "allowed-model", "允许模型")
	seedStatusModel(t, f, "blocked-model", "未授权模型")
	insertStatusUsage(t, f, "blocked-model", "", store.UsageStatusOk, "", 10, now.Add(-time.Minute))
	// SaveTeamPolicy 是乐观锁：Revision 必须等于当前版本，因此先读取再保存。
	current, err := f.store.GetTeamPolicy(context.Background(), f.team.ID)
	if err != nil || current == nil {
		t.Fatalf("读取团队策略失败: %v", err)
	}
	current.AllowedModelIDs = []string{"allowed-model"}
	if _, err := f.store.SaveTeamPolicy(context.Background(), *current); err != nil {
		t.Fatal(err)
	}
	rec := f.do("GET", "/console/api/model-status", f.memberCookie, "")
	_, models := statusModels(t, rec.Body.String())
	if _, ok := models["allowed-model"]; !ok || len(models) != 1 {
		t.Fatalf("普通用户只应看到团队允许的模型: %v", models)
	}
	// 与 /models 目录一致。
	catalog := dataOf(t, f.do("GET", "/console/api/models", f.memberCookie, ""))["models"].([]any)
	if len(catalog) != 1 || catalog[0].(map[string]any)["modelId"] != "allowed-model" {
		t.Fatalf("目录应一致: %+v", catalog)
	}
	// root 不受团队策略限制。
	_, rootModels := statusModels(t, f.do("GET", "/console/api/model-status", f.rootCookie, "").Body.String())
	if _, ok := rootModels["blocked-model"]; !ok {
		t.Fatalf("root 应看到全部启用模型: %v", rootModels)
	}
}

func TestModelStatusFollowsUsageScope(t *testing.T) {
	f, now := modelStatusFixture(t)
	const model = "scoped-model"
	seedStatusModel(t, f, model, "团队隔离测试模型")
	at := now.Add(-time.Minute)
	insertStatusUsage(t, f, model, "", store.UsageStatusOk, "", 20, at)
	for _, record := range []store.UsageRecord{
		{TeamID: f.team.ID, UserID: f.admin.ID, Status: store.UsageStatusError, ErrorType: "upstream_500"},
		{TeamID: f.otherTeam.ID, UserID: f.other.ID, Status: store.UsageStatusError, ErrorType: "upstream_500"},
		{TeamID: f.otherTeam.ID, UserID: f.other.ID, Status: store.UsageStatusError, ErrorType: "upstream_500"},
	} {
		record.ID = uuid.NewString()
		record.RequestID, record.Model, record.UpstreamModel, record.CreatedAt = record.ID, model, model, at
		if err := f.store.InsertUsage(context.Background(), record); err != nil {
			t.Fatal(err)
		}
	}

	path := "/console/api/model-status?window=1h"
	for _, tc := range []struct {
		name, cookie     string
		requests, errors float64
	}{
		{"root", f.rootCookie, 4, 3},
		{"团队 A 管理员", f.adminCookie, 2, 1},
		{"团队 B 管理员", f.otherCookie, 2, 2},
		{"团队 A 成员", f.memberCookie, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do("GET", path, tc.cookie, "")
			if rec.Code != 200 {
				t.Fatalf("查询失败: %d %s", rec.Code, rec.Body.String())
			}
			_, models := statusModels(t, rec.Body.String())
			row := models[model]
			if row["requests"] != tc.requests || row["errors"] != tc.errors {
				t.Fatalf("窗口计数不符: %+v", row)
			}
			var requests, errors float64
			for _, item := range row["buckets"].([]any) {
				bucket := item.(map[string]any)
				requests += bucket["requests"].(float64)
				errors += bucket["errors"].(float64)
			}
			if requests != tc.requests || errors != tc.errors {
				t.Fatalf("时间桶计数不符: requests=%v errors=%v", requests, errors)
			}
		})
	}
	if rec := f.do("GET", path+"&teamId="+f.otherTeam.ID, f.adminCookie, ""); rec.Code != 403 {
		t.Fatalf("团队管理员不可指定其他团队: %d %s", rec.Code, rec.Body.String())
	}
}

func TestModelStatusCachesRootForThirtySeconds(t *testing.T) {
	f, now := modelStatusFixture(t)
	seedStatusModel(t, f, "cache-model", "缓存模型")
	for i := 0; i < 3; i++ {
		insertStatusUsage(t, f, "cache-model", "", store.UsageStatusOk, "", 10, now.Add(-time.Minute))
	}
	requests := func(cookie string) (float64, string) {
		rec := f.do("GET", "/console/api/model-status?window=1h", cookie, "")
		if rec.Code != 200 {
			t.Fatalf("查询失败: %d %s", rec.Code, rec.Body.String())
		}
		data, models := statusModels(t, rec.Body.String())
		return models["cache-model"]["requests"].(float64), data["generatedAt"].(string)
	}
	first, generatedAt := requests(f.rootCookie)
	if first != 3 {
		t.Fatalf("首次应为 3: %v", first)
	}
	// 缓存期内新增的流量不可见，generatedAt 不变。
	insertStatusUsage(t, f, "cache-model", "", store.UsageStatusOk, "", 10, now.Add(-time.Minute))
	f.deps.Now = func() time.Time { return now.Add(10 * time.Second) }
	if again, at := requests(f.rootCookie); again != 3 || at != generatedAt {
		t.Fatalf("root 在 30 秒内应命中缓存: %v %s", again, at)
	}
	// 普通用户每次按自己的授权范围聚合，独立于 root 的缓存。
	if member, at := requests(f.memberCookie); member != 4 || at == generatedAt {
		t.Fatalf("成员应取得最新结果: %v %s", member, at)
	}
	if root, _ := requests(f.rootCookie); root != 3 {
		t.Fatalf("成员查询后 root 应继续命中缓存: %v", root)
	}
	// 过期后重新聚合。
	f.deps.Now = func() time.Time { return now.Add(31 * time.Second) }
	if refreshed, _ := requests(f.rootCookie); refreshed != 4 {
		t.Fatalf("缓存过期后应刷新为 4: %v", refreshed)
	}
}

// 缓存快照被多个请求共享：返回前不得被调用方修改，且并发读写要安全（配合 -race）。
func TestModelStatusCacheIsConcurrencySafeAndImmutable(t *testing.T) {
	f, now := modelStatusFixture(t)
	seedStatusModel(t, f, "race-model", "并发模型")
	for i := 0; i < 4; i++ {
		insertStatusUsage(t, f, "race-model", "", store.UsageStatusOk, "", 10, now.Add(-time.Minute))
	}
	var failures atomic.Int32
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 5; j++ {
				rec := f.do("GET", "/console/api/model-status?window=1h", f.rootCookie, "")
				// goroutine 内不能调用 t.Fatal，解析失败按不一致计数。
				var envelope struct {
					Data struct {
						Models []struct {
							ModelID  string  `json:"modelId"`
							Requests float64 `json:"requests"`
						} `json:"models"`
					} `json:"data"`
				}
				consistent := rec.Code == 200 && json.Unmarshal(rec.Body.Bytes(), &envelope) == nil
				if consistent {
					consistent = false
					for _, model := range envelope.Data.Models {
						if model.ModelID == "race-model" && model.Requests == 4 {
							consistent = true
						}
					}
				}
				if !consistent {
					failures.Add(1)
				}
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
	if failures.Load() != 0 {
		t.Fatalf("并发请求出现 %d 次不一致", failures.Load())
	}
	// 重复读取的响应字节完全一致，说明响应构建没有修改缓存快照。
	a := f.do("GET", "/console/api/model-status?window=1h", f.rootCookie, "").Body.String()
	b := f.do("GET", "/console/api/model-status?window=1h", f.rootCookie, "").Body.String()
	if a != b {
		t.Fatalf("同一缓存快照两次响应应一致:\n%s\n%s", a, b)
	}
}

func TestModelStatusWeightedQuantile(t *testing.T) {
	if weightedQuantile(nil, 0.5) != nil {
		t.Fatal("空输入应为 nil")
	}
	values := []weightedValue{{300, 1}, {100, 8}, {200, 1}}
	p50 := weightedQuantile(values, 0.5)
	p95 := weightedQuantile(values, 0.95)
	// 排序后 100(8) 200(1) 300(1)：总权重 10，P50 阈值 5 → 100；P95 阈值 9.5，累计到 200 仅 9 → 300。
	if p50 == nil || *p50 != 100 || p95 == nil || *p95 != 300 {
		t.Fatalf("加权分位不符: %v %v", fmt.Sprint(p50), fmt.Sprint(p95))
	}
	// 不得修改入参顺序。
	if values[0].value != 300 {
		t.Fatalf("入参被排序修改: %+v", values)
	}
}
