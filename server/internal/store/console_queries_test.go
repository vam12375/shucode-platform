package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestMemoryConsoleQueries(t *testing.T) {
	s, closeStore := newMemoryForTest(t)
	defer closeStore()
	testConsoleQueries(t, s)
}

func TestPostgresConsoleQueries(t *testing.T) {
	testConsoleQueries(t, NewIntegrationPostgres(t))
}

func testConsoleQueries(t *testing.T, s PlatformStore) {
	ctx := context.Background()
	team, err := s.CreateTeam(ctx, CreateTeamInput{Name: "筛选范围", QuotaCredits: "100"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateTeam(ctx, CreateTeamInput{Name: "范围外", QuotaCredits: "100"})
	if err != nil {
		t.Fatal(err)
	}
	alice := mustUser(t, ctx, s, "alice@console.test")
	bob := mustUser(t, ctx, s, "bob@console.test")
	eve := mustUser(t, ctx, s, "eve@console.test")
	for _, id := range []string{alice.ID, bob.ID} {
		if err := s.AddMember(ctx, team.ID, id, MemberRoleMember); err != nil {
			t.Fatal(err)
		}
	}
	midnight := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	t.Run("grouped-series", func(t *testing.T) {
		for i, r := range []struct {
			user, team, model string
			offset            time.Duration
			status            UsageStatus
		}{
			{alice.ID, team.ID, "A", -time.Microsecond, UsageStatusOk},
			{alice.ID, team.ID, "A", 0, UsageStatusOk},
			{bob.ID, team.ID, "A", 10 * time.Minute, UsageStatusError},
			{bob.ID, team.ID, "B", time.Hour, UsageStatusOk},
			{eve.ID, other.ID, "A", time.Hour, UsageStatusOk},
			{eve.ID, other.ID, "C", 0, UsageStatusOk},
		} {
			n := int64(i + 1)
			if err := s.InsertUsage(ctx, UsageRecord{
				ID: newUUID(), RequestID: fmt.Sprintf("grouped-%d", i),
				UserID: r.user, TeamID: r.team, Model: r.model, Status: r.status,
				CreatedAt: midnight.Add(r.offset), InputTokens: n * 2, OutputTokens: n * 3,
				CacheReadTokens: n * 4, CacheCreationTokens: n * 5, CreditsMicro: n, LatencyMs: ptr(n * 6),
			}); err != nil {
				t.Fatal(err)
			}
		}
		point := func(id, bucket string, requests, credits int64) UsageSeriesGroupRow {
			return UsageSeriesGroupRow{GroupID: id, UsageSeriesRow: UsageSeriesRow{
				BucketStart: bucket, Requests: requests, CreditsMicro: credits, InputTokens: credits * 2,
				OutputTokens: credits * 3, CacheReadTokens: credits * 4, CacheCreationTokens: credits * 5, LatencyMsSum: credits * 6,
			}}
		}
		scope := UsageFilter{TeamID: team.ID}
		const day = "2026-12-01T00:00:00"
		for _, tc := range []struct {
			name        string
			filter      UsageFilter
			granularity UsageSeriesGranularity
			dimension   UsageSeriesGroupDimension
			ids         []string
			want        []UsageSeriesGroupRow
		}{
			{"models", scope, SeriesGranularityDay, UsageSeriesGroupModel, nil, []UsageSeriesGroupRow{
				point("A", "2026-11-30T00:00:00", 1, 1), point("A", day, 2, 5), point("B", day, 1, 4),
			}},
			{"models-filtered", UsageFilter{TeamID: team.ID, From: &midnight, Status: UsageStatusOk, Models: []string{"A", "B"}}, SeriesGranularityHour, UsageSeriesGroupModel, []string{"B", "B"}, []UsageSeriesGroupRow{
				point("B", "2026-12-01T01:00:00", 1, 4),
			}},
			{"teams", UsageFilter{From: &midnight, To: ptr(midnight.Add(time.Hour)), Model: "A"}, SeriesGranularityDay, UsageSeriesGroupTeam, []string{team.ID}, []UsageSeriesGroupRow{point(team.ID, day, 2, 5)}},
			{"users", scope, SeriesGranularityHour, UsageSeriesGroupUser, []string{bob.ID, eve.ID}, []UsageSeriesGroupRow{point(bob.ID, day, 1, 3), point(bob.ID, "2026-12-01T01:00:00", 1, 4)}},
			{"ranking", scope, SeriesGranularityTotal, UsageSeriesGroupUser, []string{alice.ID}, []UsageSeriesGroupRow{point(alice.ID, "", 2, 3)}},
			{"empty", scope, SeriesGranularityDay, UsageSeriesGroupModel, []string{}, []UsageSeriesGroupRow{}},
		} {
			rows, err := s.AggregateUsageSeriesByGroup(ctx, tc.filter, tc.granularity, tc.dimension, tc.ids)
			if err != nil {
				t.Fatalf("%s %v", tc.name, err)
			}
			assertJSONEq(t, rows, tc.want, tc.name)
		}
		if _, err := s.AggregateUsageSeriesByGroup(ctx, UsageFilter{}, SeriesGranularityTotal, UsageSeriesGroupUser, nil); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("成员排行缺少团队范围时必须拒绝: %v", err)
		}
		models, err := s.ListUsageModels(ctx, scope)
		if err != nil {
			t.Fatal(err)
		}
		assertJSONEq(t, models, []string{"A", "B"}, "历史型号仅在团队范围内去重")
	})

	t.Run("device-pages-summary", func(t *testing.T) {
		now := midnight.Add(time.Hour)
		since := now.Add(-24 * time.Hour)
		used := map[int]time.Time{1: midnight.Add(-time.Microsecond), 2: midnight, 3: midnight, 4: now, 6: since.Add(-time.Microsecond)}
		id := func(i int) string { return fmt.Sprintf("12345678-aaaa-4000-8000-%012d", i) }
		at := since.Add(-time.Hour)
		// 未加入团队的设备排在列表前面，团队筛选必须在分页之前完成。
		for i := 1; i <= 507; i++ {
			user := alice
			if i == 6 {
				user = bob
			} else if i > 6 {
				user = eve
			}
			token := DeviceTokenRecord{ID: id(i), UserID: user.ID, Name: "test", TokenHash: fmt.Sprintf("fixture-%d", i), TokenCiphertext: "fixture", TokenHint: "test", CreatedAt: at}
			if err := s.CreateDeviceToken(ctx, token); err != nil {
				t.Fatal(err)
			}
			if last, ok := used[i]; ok {
				if err := s.TouchDeviceToken(ctx, token.ID, last); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := s.RevokeDeviceToken(ctx, id(3), now); err != nil {
			t.Fatal(err)
		}
		detail, err := s.ListDeviceTokensPage(ctx, DeviceTokenFilter{ID: id(1), UserID: alice.ID, TeamID: team.ID})
		if err != nil || len(detail) != 1 || detail[0].ID != id(1) || detail[0].UserEmail != alice.Email {
			t.Fatalf("按 ID 查询未命中分页外的设备: %v", err)
		}
		for _, filter := range []DeviceTokenFilter{{ID: id(1), UserID: bob.ID}, {ID: id(1), TeamID: other.ID}} {
			if got, err := s.ListDeviceTokensPage(ctx, filter); err != nil || len(got) != 0 {
				t.Fatalf("设备详情越过用户或团队范围: %v", err)
			}
		}
		all, err := s.ListDeviceTokensPage(ctx, DeviceTokenFilter{Limit: 501})
		if err != nil || len(all) != 501 || all[500].ID != id(7) {
			t.Fatalf("分页需多读一条用于下一页探测: %d %v", len(all), err)
		}
		f := DeviceTokenFilter{TeamID: team.ID, Limit: 2}
		for i := 6; i >= 2; i -= 2 {
			page, err := s.ListDeviceTokensPage(ctx, f)
			if err != nil || len(page) != 2 || page[0].ID != id(i) || page[1].ID != id(i-1) {
				t.Fatalf("设备同时间游标分页错误: %d %v", i, err)
			}
			for _, row := range page {
				if row.TokenHash != "" || row.TokenCiphertext != "" || (row.UserEmail != alice.Email && row.UserEmail != bob.Email) {
					t.Fatal("设备页仅应包含所属成员邮箱和展示字段")
				}
				if row.LastUsedAt != nil {
					*row.LastUsedAt = time.Time{}
				}
			}
			f.CursorCreatedAt, f.CursorID = &page[1].CreatedAt, page[1].ID
		}
		stats := func(filter DeviceTokenFilter, teams, daily bool) *DeviceTokenSummary {
			t.Helper()
			result, err := s.SummarizeDeviceTokens(ctx, filter, since, since.Add(-24*time.Hour), teams, daily)
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		assertJSONEq(t, stats(f, false, false), map[string]any{
			"total": 6, "active": 5, "recentlyActive": 2, "teams": []any{}, "daily": []any{},
		}, "团队总数独立于分页和可选分组")
		assertJSONEq(t, stats(DeviceTokenFilter{}, true, true), map[string]any{
			"total": 507, "active": 506, "recentlyActive": 2,
			"teams": []any{map[string]any{"teamId": team.ID, "total": 6, "active": 5, "recentlyActive": 2}},
			"daily": []any{map[string]any{"day": "2026-11-30", "active": 2}, map[string]any{"day": "2026-12-01", "active": 1}},
		}, "全局统计不截断，按上海日界汇总未吊销设备")
		own := stats(DeviceTokenFilter{UserID: alice.ID}, true, false)
		if own.Total != 5 || own.Active != 4 || own.RecentlyActive != 2 || len(own.Teams) != 0 {
			t.Fatalf("用户设备统计越界: %+v", own)
		}
	})
}
