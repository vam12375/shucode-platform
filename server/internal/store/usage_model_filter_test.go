package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func testUsageModelFilterPaginationExport(t *testing.T, ctx context.Context, s PlatformStore) {
	user := mustUser(t, ctx, s, "model-filter-pagination@test.local")
	team, err := s.CreateTeam(ctx, CreateTeamInput{Name: "多模型筛选分页", QuotaCredits: "100"})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	// 故意乱序插入同一时间的 UUID，确保分页不能依赖插入顺序或数据库物理顺序。
	for _, index := range []int{3, 1, 4, 2, 6, 5} {
		model := "media:route-pool-1k"
		if index%2 == 0 {
			model = "media:route-pool-2k"
		}
		if index == 5 {
			model = "media:excluded-model"
		}
		at := base
		if index == 6 {
			at = base.Add(-time.Second)
		}
		if err := s.InsertUsage(ctx, UsageRecord{
			ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", 7000+index), RequestID: fmt.Sprintf("model-filter-%d", index),
			UserID: user.ID, TeamID: team.ID, Model: model, UpstreamModel: "private-route", Status: UsageStatusOk,
			CreditsMicro: int64(index), CreatedAt: at, LatencyMs: ptr(int64(index)), ClientIP: "192.0.2.1",
		}); err != nil {
			t.Fatal(err)
		}
	}
	filter := UsageFilter{TeamID: team.ID, Models: []string{"media:route-pool-1k", "media:route-pool-2k"}, Limit: ptr(int64(2))}
	ids := func(rows []UsageRecord, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(rows))
		for i, row := range rows {
			out[i] = row.RequestID
		}
		return out
	}
	want := []string{"model-filter-4", "model-filter-3", "model-filter-2", "model-filter-1", "model-filter-6"}
	var got []string
	for range 4 {
		page, err := s.ListUsage(ctx, filter)
		got = append(got, ids(page, err)...)
		if len(page) == 0 {
			break
		}
		last := page[len(page)-1]
		filter.CursorCreatedAt, filter.CursorID = &last.CreatedAt, last.ID
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("多模型分页必须不丢失、不重复、按(时间,UUID)倒序: got %v want %v", got, want)
	}
	filter.CursorCreatedAt, filter.CursorID = nil, ""
	if got := ids(s.ListUsageForExport(ctx, filter, 3)); !reflect.DeepEqual(got, want[:3]) {
		t.Fatalf("导出上限独立于页面上限且沿用多模型过滤: %v", got)
	}
	if got := ids(s.ListUsageForExport(ctx, filter, 100)); !reflect.DeepEqual(got, want) {
		t.Fatalf("全量导出必须保留筛选与稳定顺序: %v", got)
	}
	for _, routing := range []bool{false, true} {
		rows, err := s.ListUsageCSV(ctx, filter, 3, routing)
		if err != nil || len(rows) != 3 {
			t.Fatalf("CSV 行数 %d, err=%v", len(rows), err)
		}
		wantModel, wantIP := "", ""
		if routing {
			wantModel, wantIP = "private-route", "192.0.2.1"
		}
		for i, row := range rows {
			if row.RequestID != want[i] || row.UpstreamModel != wantModel || row.ClientIP != wantIP || row.LatencyMs == nil || *row.LatencyMs != row.CreditsMicro {
				t.Fatalf("CSV 顺序或路由投影错误: %+v", row)
			}
		}
	}
	// 同一筛选下分别覆盖跨批、恰好到达上限、多一条截断与回调失败。
	for _, limit := range []int64{4, 5, 6} {
		expected := min(int64(len(want)), limit)
		var exported []string
		n, err := s.StreamUsageCSV(ctx, filter, limit, false, 2, func(batch UsageCSVBatch) error {
			if batch.Count != expected || batch.Truncated != (limit < int64(len(want))) || len(batch.Rows) > 2 {
				t.Fatalf("CSV 批次信息错误: %+v", batch)
			}
			for _, row := range batch.Rows {
				if row.UpstreamModel != "" || row.ClientIP != "" {
					t.Fatal("非 root CSV 出现路由信息")
				}
				exported = append(exported, row.RequestID)
			}
			return nil
		})
		if err != nil || n != expected || !reflect.DeepEqual(exported, want[:expected]) {
			t.Fatalf("limit=%d n=%d got=%v err=%v", limit, n, exported, err)
		}
	}
	stop := errors.New("模拟下载中断")
	batches := 0
	n, err := s.StreamUsageCSV(ctx, filter, 10, true, 2, func(UsageCSVBatch) error {
		batches++
		if batches == 2 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || n != 2 || batches != 2 {
		t.Fatalf("失败批次不应计入已完成行数: n=%d batches=%d err=%v", n, batches, err)
	}
	filter.Model = "media:route-pool-1k"
	if got := ids(s.ListUsageForExport(ctx, filter, 100)); !reflect.DeepEqual(got, []string{"model-filter-3", "model-filter-1"}) {
		t.Fatalf("单模型与多模型条件取交集: %v", got)
	}
	filter.Model, filter.Models = "", []string{}
	if got := ids(s.ListUsage(ctx, filter)); len(got) != 0 {
		t.Fatalf("空多模型集合不得退化为未筛选: %v", got)
	}
	if got := ids(s.ListUsageForExport(ctx, filter, 100)); len(got) != 0 {
		t.Fatalf("空集合导出不得泄露未授权模型: %v", got)
	}
	if rows, err := s.ListUsageCSV(ctx, filter, 100, true); err != nil || len(rows) != 0 {
		t.Fatalf("空集合 CSV 应返回空列表: %d, %v", len(rows), err)
	}
	filter.Models = nil
	if got := ids(s.ListUsageForExport(ctx, filter, 100)); len(got) != 6 {
		t.Fatalf("nil集合表示不按多模型筛选: %v", got)
	}
	// 延迟结算会补入游标之后的历史记录，已发头的批次必须继续读取同一快照。
	filter.Models = []string{"media:route-pool-1k", "media:route-pool-2k"}
	var snapshot []string
	count, err := s.StreamUsageCSV(ctx, filter, 10, false, 2, func(batch UsageCSVBatch) error {
		if len(snapshot) == 0 {
			writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if err := s.InsertUsage(writeCtx, UsageRecord{
				ID: "00000000-0000-4000-8000-000000007007", RequestID: "model-filter-delayed",
				UserID: user.ID, TeamID: team.ID, Model: filter.Models[0], UpstreamModel: "private-route",
				Status: UsageStatusOk, CreatedAt: base.Add(-time.Millisecond),
			}); err != nil {
				return err
			}
		}
		for _, row := range batch.Rows {
			snapshot = append(snapshot, row.RequestID)
		}
		return nil
	})
	if err != nil || count != int64(len(want)) || !reflect.DeepEqual(snapshot, want) {
		t.Fatalf("跨批混入新记录: got=%v want=%v err=%v", snapshot, want, err)
	}
}
