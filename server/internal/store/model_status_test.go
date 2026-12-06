package store

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
)

// testModelStatus 夹紧 AggregateModelStatus 的口径：只计 ok/error、剔除 aborted 与非渠道原因的错误、
// 桶按 Unix epoch 对齐的 UTC、延迟只取 ok、左闭右开、按模型与渠道过滤。Postgres 与内存必须一致。
func testModelStatus(t *testing.T, ctx context.Context, s PlatformStore) {
	u := mustUser(t, ctx, s, "model-status@test.local")
	suffix := fmt.Sprint(time.Now().UnixNano())
	team, err := s.CreateTeam(ctx, CreateTeamInput{Name: "模型状态团队-" + suffix, QuotaCredits: "100.00000000"})
	if err != nil {
		t.Fatal(err)
	}
	newProvider := func(name string) string {
		p, err := s.CreateUpstreamProvider(ctx, CreateUpstreamProviderInput{
			Name: name + "-" + suffix, BaseURL: "https://status.example.com", Protocol: ProtocolOpenAIChatCompletions,
			APIKeyCiphertext: "v1.iv.ct.tag", APIKeyHint: "abcd",
		})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	p1, p2 := newProvider("status-p1"), newProvider("status-p2")
	modelA, modelB := "ms-a-"+suffix, "ms-b-"+suffix

	// 2026-10-18 02:00 UTC 恰好是 60/30/5 分钟桶的边界，也属于 360 分钟桶 [00:00,06:00)。
	base := time.Date(2026, 10, 18, 2, 0, 0, 0, time.UTC)
	insert := func(model, provider string, status UsageStatus, errorType string, latency *int64, at time.Time) {
		t.Helper()
		id := uuid.NewString()
		if err := s.InsertUsage(ctx, UsageRecord{
			ID: id, RequestID: id, UserID: u.ID, TeamID: team.ID, Model: model, UpstreamModel: model,
			ProviderID: provider, Status: status, ErrorType: errorType, LatencyMs: latency, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	ms := func(v int64) *int64 { return &v }

	// 桶 0 [02:00,03:00)：3 ok、1 个计入的 error、3 个不应计入的记录。
	insert(modelA, p1, UsageStatusOk, "", ms(100), base.Add(1*time.Minute))
	insert(modelA, p1, UsageStatusOk, "", ms(200), base.Add(2*time.Minute))
	insert(modelA, p2, UsageStatusOk, "", ms(300), base.Add(3*time.Minute))
	insert(modelA, p2, UsageStatusError, "upstream_500", ms(9000), base.Add(4*time.Minute))
	insert(modelA, "", UsageStatusAborted, "client_aborted", ms(5), base.Add(5*time.Minute))
	insert(modelA, p2, UsageStatusError, "upstream_400", nil, base.Add(6*time.Minute))
	insert(modelA, p2, UsageStatusError, "empty_result", nil, base.Add(7*time.Minute))
	// 其余被排除的调用方类错误，以及 error_type 为空的失败（后者必须计入，Postgres 走 COALESCE，内存走空串比较）。
	insert(modelA, p2, UsageStatusError, "upstream_413", nil, base.Add(8*time.Minute))
	insert(modelA, p2, UsageStatusError, "upstream_415", nil, base.Add(9*time.Minute))
	insert(modelA, p2, UsageStatusError, "upstream_422", nil, base.Add(11*time.Minute))
	insert(modelA, p2, UsageStatusError, "background_cancelled", nil, base.Add(12*time.Minute))
	insert(modelA, p2, UsageStatusError, "background_canceled", nil, base.Add(13*time.Minute))
	// 空 error_type 的失败放进 02:00 的 5 分钟桶（02:04:30），避免多出一个 5 分钟桶影响下方的对齐断言。
	insert(modelA, p2, UsageStatusError, "", nil, base.Add(4*time.Minute+30*time.Second))
	// 桶 1 [03:00,04:00)：无渠道归属、无延迟的成功请求。
	insert(modelA, "", UsageStatusOk, "", nil, base.Add(90*time.Minute))
	// 边界：Until 为开区间，Since 之前不计入。
	insert(modelA, p1, UsageStatusOk, "", ms(1), base.Add(3*time.Hour))
	insert(modelA, p1, UsageStatusOk, "", ms(1), base.Add(-time.Second))
	// 另一个模型，用于验证 ModelIDs 过滤。
	insert(modelB, p1, UsageStatusError, "upstream_503", nil, base.Add(10*time.Minute))

	window := ModelStatusFilter{Since: base, Until: base.Add(3 * time.Hour), BucketMinutes: 60, ModelIDs: []string{modelA}}
	rows, err := s.AggregateModelStatus(ctx, window)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("应只返回 2 个非空桶: %+v", rows)
	}
	first, second := rows[0], rows[1]
	if first.ModelID != modelA || first.ProviderID != "" || !first.BucketStart.Equal(base) || first.BucketStart.Location() != time.UTC {
		t.Fatalf("桶 0 身份/时间不符: %+v", first)
	}
	if first.Success != 3 || first.Errors != 2 {
		t.Fatalf("桶 0 应为 3 成功 2 失败(upstream_500 与空 error_type 计入；aborted、400/413/415/422、empty_result、后台取消不计): %+v", first)
	}
	if first.P50LatencyMs == nil || *first.P50LatencyMs != 200 || first.P95LatencyMs == nil || math.Abs(*first.P95LatencyMs-290) > 1e-6 {
		t.Fatalf("桶 0 分位应只取 ok 记录: %+v", first)
	}
	if !second.BucketStart.Equal(base.Add(time.Hour)) || second.Success != 1 || second.Errors != 0 || second.P50LatencyMs != nil || second.P95LatencyMs != nil {
		t.Fatalf("桶 1 不符(无延迟样本分位应为 nil): %+v", second)
	}

	// 返回副本：改动结果不得影响下次查询。
	*first.P50LatencyMs = -1
	again, err := s.AggregateModelStatus(ctx, window)
	if err != nil || len(again) != 2 || again[0].P50LatencyMs == nil || *again[0].P50LatencyMs != 200 {
		t.Fatalf("结果必须是副本: %v %+v", err, again)
	}

	// 按渠道：桶 0 拆成 p1/p2，桶 1 归属为空串。
	// 不断言渠道间排序（Postgres 文本排序规则与 Go 字节序可能不同），只断言桶起点升序。
	window.ByProvider = true
	byProvider, err := s.AggregateModelStatus(ctx, window)
	if err != nil {
		t.Fatal(err)
	}
	type cell struct{ success, errors int64 }
	type cellKey struct {
		provider string
		bucket   int64
	}
	got := map[cellKey]cell{}
	for _, row := range byProvider {
		got[cellKey{row.ProviderID, row.BucketStart.Unix()}] = cell{row.Success, row.Errors}
	}
	want := map[cellKey]cell{
		{p1, base.Unix()}:                {2, 0},
		{p2, base.Unix()}:                {1, 2},
		{"", base.Add(time.Hour).Unix()}: {1, 0},
	}
	if len(byProvider) != len(want) || len(got) != len(want) {
		t.Fatalf("按渠道行数不符: %+v", byProvider)
	}
	for key, expected := range want {
		if got[key] != expected {
			t.Fatalf("按渠道 %+v 不符: got %+v want %+v", key, got[key], expected)
		}
	}
	for i := 1; i < len(byProvider); i++ {
		if byProvider[i].BucketStart.Before(byProvider[i-1].BucketStart) {
			t.Fatalf("结果应按桶起点升序: %+v", byProvider)
		}
	}

	// ModelIDs 为空表示不过滤：应能看到 modelB 的失败（upstream_503 计入）。
	window.ByProvider, window.ModelIDs = false, nil
	all, err := s.AggregateModelStatus(ctx, window)
	if err != nil {
		t.Fatal(err)
	}
	foundB := false
	for _, row := range all {
		if row.ModelID == modelB && row.Errors == 1 && row.Success == 0 {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("未过滤时应包含 modelB 的计入错误: %+v", all)
	}

	// epoch 对齐：5 分钟桶下，02:01~02:04 的记录同落 02:00 桶；03:30 的成功记录落在 03:30 桶；无流量的桶不返回。
	fiveMin, err := s.AggregateModelStatus(ctx, ModelStatusFilter{Since: base, Until: base.Add(2 * time.Hour), BucketMinutes: 5, ModelIDs: []string{modelA}})
	if err != nil || len(fiveMin) != 2 || !fiveMin[0].BucketStart.Equal(base) || !fiveMin[1].BucketStart.Equal(base.Add(90*time.Minute)) {
		t.Fatalf("5 分钟桶对齐不符: %v %+v", err, fiveMin)
	}
	sixHours, err := s.AggregateModelStatus(ctx, ModelStatusFilter{Since: base, Until: base.Add(3 * time.Hour), BucketMinutes: 360, ModelIDs: []string{modelA}})
	if err != nil || len(sixHours) != 1 || !sixHours[0].BucketStart.Equal(time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)) || sixHours[0].Success != 4 || sixHours[0].Errors != 2 {
		t.Fatalf("360 分钟桶应对齐 epoch 并合并: %v %+v", err, sixHours)
	}

	// 同一团队的其他用户与同一用户的其他团队只能在授权范围内计入。
	otherUser := mustUser(t, ctx, s, "model-status-other@test.local")
	otherTeam, err := s.CreateTeam(ctx, CreateTeamInput{Name: "模型状态其他团队-" + suffix, QuotaCredits: "100.00000000"})
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []struct{ teamID, userID string }{
		{team.ID, otherUser.ID},
		{otherTeam.ID, u.ID},
	} {
		id := uuid.NewString()
		if err := s.InsertUsage(ctx, UsageRecord{
			ID: id, RequestID: id, TeamID: scope.teamID, UserID: scope.userID, Model: modelA, UpstreamModel: modelA,
			Status: UsageStatusError, ErrorType: "upstream_500", CreatedAt: base.Add(time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	window.ModelIDs = []string{modelA}
	for _, tc := range []struct {
		name, teamID, userID string
		errors               int64
	}{
		{"global", "", "", 4},
		{"team", team.ID, "", 3},
		{"user", "", u.ID, 3},
		{"team-and-user", team.ID, u.ID, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := window
			filter.TeamID, filter.UserID = tc.teamID, tc.userID
			rows, err := s.AggregateModelStatus(ctx, filter)
			if err != nil || len(rows) != 2 || rows[0].Success != 3 || rows[0].Errors != tc.errors {
				t.Fatalf("聚合范围计数不符: %v %+v", err, rows)
			}
		})
	}
}
