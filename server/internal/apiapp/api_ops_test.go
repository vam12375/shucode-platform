package apiapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestUsageReasoningUnknownRemainsNullable(t *testing.T) {
	f := newAPIFixture(t)
	cookie := f.loginAdmin()
	ctx := context.Background()
	admin, _ := f.store.FindUserByEmail(ctx, "admin@mendao.chat")
	teams, _ := f.store.ListTeams(ctx)
	for i, model := range []string{"historical-model", "media:source-analysis"} {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", 910+i)
		if err := f.store.InsertUsage(ctx, store.UsageRecord{ID: id, RequestID: id, TeamID: teams[0].Team.ID, UserID: admin.ID, Model: model, Status: store.UsageStatusOk, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		response := f.do("GET", "/console/api/usage?requestId="+id, cookie, "")
		records := dataOf(t, response)["records"].([]any)
		if len(records) != 1 {
			t.Fatal("request missing", response.Body.String())
		}
		row := records[0].(map[string]any)
		for _, field := range []string{"reasoningEffort", "reasoningBudgetTokens"} {
			value, exists := row[field]
			if !exists || value != nil {
				t.Fatalf("unknown %s must remain explicit null: %+v", field, row)
			}
		}
	}
}

type blockingUsageCSVStore struct {
	store.PlatformStore
	started chan struct{}
	release chan struct{}
}

func (s *blockingUsageCSVStore) StreamUsageCSV(ctx context.Context, filter store.UsageFilter, max int64, routing bool, batchSize int64, onBatch func(store.UsageCSVBatch) error) (int64, error) {
	select {
	case s.started <- struct{}{}:
	default:
		return 0, fmt.Errorf("超限请求进入了查询")
	}
	select {
	case <-s.release:
		return s.PlatformStore.StreamUsageCSV(ctx, filter, max, routing, batchSize, onBatch)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (s *blockingUsageCSVStore) ListUsageCSV(ctx context.Context, filter store.UsageFilter, max int64, routing bool) ([]store.UsageCSVRow, error) {
	select {
	case s.started <- struct{}{}:
	default:
		return nil, fmt.Errorf("超限请求进入了查询")
	}
	select {
	case <-s.release:
		return s.PlatformStore.ListUsageCSV(ctx, filter, max, routing)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestUsageExportConcurrency(t *testing.T) {
	f := newAPIFixture(t)
	cookie := f.loginAdmin()
	db := &blockingUsageCSVStore{PlatformStore: f.store, started: make(chan struct{}, maxConcurrentUsageExports), release: make(chan struct{})}
	f.deps.Store = db
	const path = "/console/api/usage/export"
	results := make(chan int, maxConcurrentUsageExports+1)
	for range maxConcurrentUsageExports {
		go func() { results <- f.do("GET", path, cookie, "").Code }()
	}
	for range maxConcurrentUsageExports {
		select {
		case <-db.started:
		case <-time.After(5 * time.Second):
			close(db.release)
			t.Fatal("导出未进入查询")
		}
	}
	go func() {
		rec := f.do("GET", path, cookie, "")
		if rec.Header().Get("Retry-After") == "" {
			t.Error("缺少重试提示")
		}
		results <- rec.Code
	}()
	select {
	case code := <-results:
		if code != 429 {
			t.Errorf("并发已满时返回 %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Error("并发已满不应排队")
	}
	close(db.release)
	for range maxConcurrentUsageExports {
		if code := <-results; code != 200 {
			t.Errorf("导出失败 %d", code)
		}
	}
	if rec := f.do("GET", path, cookie, ""); rec.Code != 200 {
		t.Fatalf("导出结束后未释放槽位 %d", rec.Code)
	}
}

type simulatedUsageCSVStore struct {
	store.PlatformStore
	matches int64
	failAt  int
}

func (s *simulatedUsageCSVStore) StreamUsageCSV(_ context.Context, _ store.UsageFilter, max int64, _ bool, batchSize int64, emit func(store.UsageCSVBatch) error) (int64, error) {
	count := min(max, s.matches)
	var sent int64
	for page := 1; sent < count; page++ {
		if page == s.failAt {
			return sent, errors.New("模拟分页查询失败")
		}
		rows := make([]store.UsageCSVRow, min(batchSize, count-sent))
		if err := emit(store.UsageCSVBatch{Rows: rows, Count: count, Truncated: s.matches > max}); err != nil {
			return sent, err
		}
		sent += int64(len(rows))
	}
	return sent, nil
}

func TestUsageExportSnapshotHeaders(t *testing.T) {
	f := newAPIFixture(t)
	cookie := f.loginAdmin()
	f.deps.Env.PublicConsoleOrigin = "https://console.example.test"
	f.engine = New(f.deps)
	const path = "/console/api/usage/export"
	for _, matches := range []int64{0, store.UsageExportStreamBatchSize, store.UsageExportStreamBatchSize + 1, store.MaxUsageExportRows, store.MaxUsageExportRows + 1} {
		f.deps.Store = &simulatedUsageCSVStore{PlatformStore: f.store, matches: matches}
		response := f.do("GET", path, cookie, "")
		headers := response.Result().Header // 必须是首字节时的头，不能用后补的 Trailer。
		expected := min(matches, store.MaxUsageExportRows)
		if response.Code != http.StatusOK || headers.Get("X-Usage-Export-Count") != strconv.FormatInt(expected, 10) ||
			headers.Get("X-Usage-Export-Limit") != strconv.Itoa(store.MaxUsageExportRows) ||
			(headers.Get("X-Usage-Export-Truncated") == "1") != (matches > store.MaxUsageExportRows) ||
			!strings.Contains(headers.Get("Access-Control-Expose-Headers"), "X-Usage-Export-Truncated") {
			t.Fatalf("匹配 %d 行，响应 %d，头 %v", matches, response.Code, headers)
		}
		if got := strings.Count(response.Body.String(), "\n"); int64(got) != expected+1 {
			t.Fatalf("匹配 %d 条，含表头应有 %d 行，实际 %d 行", matches, expected+1, got)
		}
	}
}

func TestUsageExportAbortOnQueryFailure(t *testing.T) {
	f := newAPIFixture(t)
	cookie := f.loginAdmin()
	const path = "/console/api/usage/export"
	db := &simulatedUsageCSVStore{PlatformStore: f.store, matches: store.UsageExportStreamBatchSize + 1, failAt: 1}
	f.deps.Store = db
	if response := f.do("GET", path, cookie, ""); response.Code != http.StatusInternalServerError || response.Header().Get("Content-Disposition") != "" {
		t.Fatal("首批查询失败不能返回 CSV 附件")
	}
	db.failAt = 2
	// ResponseRecorder 不能判断 HTTP 传输是否被截断，必须通过本地真实连接验证。
	server := httptest.NewServer(f.engine)
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", cookie)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK || n == 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("半份 CSV 应触发下载失败，status=%d bytes=%d err=%v", resp.StatusCode, n, err)
	}
	logs, err := f.store.ListAuditLogs(t.Context(), store.AuditLogFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, log := range logs {
		if log.Action == "usage.export" {
			var event struct {
				Count      int64 `json:"count"`
				Incomplete bool  `json:"incomplete"`
			}
			if err := json.Unmarshal(log.Detail, &event); err != nil || !event.Incomplete || event.Count != store.UsageExportStreamBatchSize {
				t.Fatalf("中断的导出应记录已完成批次: %+v err=%v", event, err)
			}
			return
		}
	}
	t.Fatal("缺少导出中断审计")
}

func TestUsageExportRequestIDAndOps(t *testing.T) {
	f := newAPIFixture(t)
	adminCookie := f.loginAdmin()
	ctx := context.Background()
	admin, err := f.store.FindUserByEmail(ctx, "admin@mendao.chat")
	if err != nil || admin == nil {
		t.Fatalf("管理员不存在: %v", err)
	}
	teams, err := f.store.ListTeams(ctx)
	if err != nil || len(teams) == 0 {
		t.Fatalf("演示团队不存在: %v", err)
	}
	team := teams[0].Team
	requestID := "api-ops-" + time.Now().UTC().Format("150405.00000000")
	latency := int64(123)
	budget := int64(8192)
	if err := f.store.InsertUsage(ctx, store.UsageRecord{
		ID: "00000000-0000-4000-8000-000000000901", RequestID: requestID,
		UserID: admin.ID, TeamID: team.ID, Model: "claude-sonnet-4-5", UpstreamModel: "claude-sonnet-4-5",
		InputTokens: 10, OutputTokens: 5, CreditsMicro: 123_456, Status: store.UsageStatusOk,
		LatencyMs: &latency, CreatedAt: time.Now().UTC(),
		ReasoningEffort: "max", ReasoningBudgetTokens: &budget,
	}); err != nil {
		t.Fatal(err)
	}

	// requestId 过滤。
	usageRec := f.do("GET", "/console/api/usage?requestId="+requestID, adminCookie, "")
	if usageRec.Code != 200 {
		t.Fatalf("按 requestId 查询失败: %d %s", usageRec.Code, usageRec.Body.String())
	}
	records := dataOf(t, usageRec)["records"].([]any)
	if len(records) != 1 {
		t.Fatalf("requestId 过滤应命中 1 条: %d", len(records))
	}
	row := records[0].(map[string]any)
	if row["reasoningEffort"] != "max" || row["reasoningBudgetTokens"] != float64(8192) {
		t.Fatalf("actual request reasoning missing in root list: %+v", row)
	}

	// CSV 导出（含 UTF-8 BOM 与 request_id）。
	exportRec := f.do("GET", "/console/api/usage/export?requestId="+requestID, adminCookie, "")
	if exportRec.Code != 200 || !strings.Contains(exportRec.Header().Get("content-type"), "text/csv") {
		t.Fatalf("导出响应不符: %d %s", exportRec.Code, exportRec.Header().Get("content-type"))
	}
	body := exportRec.Body.String()
	if !strings.HasPrefix(body, "\ufeff") || !strings.Contains(body, requestID) || !strings.Contains(body, "request_id") || !strings.Contains(body, "思考强度") || !strings.Contains(body, ",max,8192,") {
		t.Fatalf("CSV 内容不符: %s", body)
	}

	// ops 概览。
	overviewRec := f.do("GET", "/console/api/ops/overview?hours=1", adminCookie, "")
	if overviewRec.Code != 200 {
		t.Fatalf("ops overview 失败: %d %s", overviewRec.Code, overviewRec.Body.String())
	}
	overview := dataOf(t, overviewRec)
	if overview["requests"].(float64) < 1 || overview["creditsMicro"].(float64) < 123_456 {
		t.Fatalf("ops overview 指标不符: %v", overview)
	}
	seriesRec := f.do("GET", "/console/api/ops/series?hours=1&bucketMinutes=5", adminCookie, "")
	if seriesRec.Code != 200 {
		t.Fatalf("ops series 失败: %d %s", seriesRec.Code, seriesRec.Body.String())
	}
	points := dataOf(t, seriesRec)["series"].([]any)
	if len(points) != 1 {
		t.Fatalf("ops series 桶数不符: %v", points)
	}
	point := points[0].(map[string]any)
	if point["p50LatencyMs"] != float64(latency) || point["p95LatencyMs"] != float64(latency) {
		t.Fatalf("ops series 延迟分位不符: %v", point)
	}

	// 告警规则创建与列表。
	ruleRec := f.do("POST", "/console/api/ops/alert-rules", adminCookie,
		`{"name":"错误率-API测试","metric":"error_rate","threshold":0.1,"windowMinutes":15,"enabled":true}`)
	if ruleRec.Code != 200 {
		t.Fatalf("创建告警规则失败: %d %s", ruleRec.Code, ruleRec.Body.String())
	}
	rulesRec := f.do("GET", "/console/api/ops/alert-rules", adminCookie, "")
	if rulesRec.Code != 200 || len(dataOf(t, rulesRec)["rules"].([]any)) != 1 {
		t.Fatalf("告警规则列表不符: %d %s", rulesRec.Code, rulesRec.Body.String())
	}

	// 团队流控字段写入并回读。
	patchRec := f.do("PATCH", "/console/api/teams/"+team.ID, adminCookie,
		`{"rpmLimit":60,"tpmLimit":120000,"concurrencyLimit":4}`)
	if patchRec.Code != 200 {
		t.Fatalf("更新团队流控失败: %d %s", patchRec.Code, patchRec.Body.String())
	}
	teamData := dataOf(t, patchRec)["team"].(map[string]any)
	if teamData["rpmLimit"].(float64) != 60 || teamData["tpmLimit"].(float64) != 120000 ||
		teamData["concurrencyLimit"].(float64) != 4 {
		t.Fatalf("团队流控回读不符: %v", teamData)
	}
}

func TestOpsAlertRuleValidation(t *testing.T) {
	f := newAPIFixture(t)
	adminCookie := f.loginAdmin()
	badMetric := f.do("POST", "/console/api/ops/alert-rules", adminCookie,
		`{"name":"bad","metric":"unknown","threshold":1}`)
	if badMetric.Code != 400 {
		t.Fatalf("未知指标应 400: %d %s", badMetric.Code, badMetric.Body.String())
	}
	badThreshold := f.do("POST", "/console/api/ops/alert-rules", adminCookie,
		`{"name":"bad","metric":"error_rate","threshold":-1}`)
	if badThreshold.Code != 400 {
		t.Fatalf("负阈值应 400: %d %s", badThreshold.Code, badThreshold.Body.String())
	}
}
