package apiapp

import (
	"context"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type consoleQueryCounter struct {
	store.PlatformStore
	summaries, costs, pages int
}

func (s *consoleQueryCounter) AggregateUsage(ctx context.Context, filter store.UsageFilter) ([]store.UsageAggregateRow, error) {
	s.summaries++
	return s.PlatformStore.AggregateUsage(ctx, filter)
}

func (s *consoleQueryCounter) AggregateUsageCosts(ctx context.Context, filter store.UsageFilter) (*store.UsageCostSummary, error) {
	s.costs++
	return s.PlatformStore.AggregateUsageCosts(ctx, filter)
}

func (s *consoleQueryCounter) ListUsage(ctx context.Context, filter store.UsageFilter) ([]store.UsageRecord, error) {
	s.pages++
	return s.PlatformStore.ListUsage(ctx, filter)
}

func TestConsoleSplitUsageAndGroupedSeries(t *testing.T) {
	f := newTenantFixture(t)
	models := installDisplayModels(t, f.apiFixture)
	ctx := context.Background()
	at := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	for _, entry := range []struct{ team, user, model string }{
		{f.team.ID, f.member.ID, "media:" + models[0].ID},
		{f.team.ID, f.member.ID, "media:" + models[1].ID},
		{f.team.ID, f.member.ID, "media:deleted-private"},
		{f.team.ID, f.admin.ID, "deepseek-flash"},
		{f.otherTeam.ID, f.other.ID, "deepseek-flash"},
	} {
		latency := int64(7)
		if err := f.store.InsertUsage(ctx, store.UsageRecord{ID: uuid.NewString(), RequestID: uuid.NewString(), UserID: entry.user, TeamID: entry.team, Model: entry.model, Status: store.UsageStatusOk, CreatedAt: at, CreditsMicro: 5, InputTokens: 6, OutputTokens: 2, CacheReadTokens: 3, CacheCreationTokens: 1, LatencyMs: &latency}); err != nil {
			t.Fatal(err)
		}
	}
	counter := &consoleQueryCounter{PlatformStore: f.store}
	f.deps.Store = counter
	get := func(path, cookie string) map[string]any {
		t.Helper()
		rec := f.do("GET", "/console/api/usage"+path, cookie, "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if cookie != f.rootCookie && (strings.Contains(rec.Body.String(), "toapis-") || strings.Contains(rec.Body.String(), "deleted-private")) {
			t.Fatalf("internal ID in %s", path)
		}
		return dataOf(t, rec)
	}
	const bounds = "from=2026-11-30T16:00:00&to=2026-12-01T15:59:59.999999999"
	batch := "/series/batch?" + bounds + "&groupBy="
	for _, cookie := range []string{f.rootCookie, f.adminCookie, f.memberCookie} {
		query := "?teamId=" + f.team.ID + "&" + bounds
		all := get(query+"&limit=1", cookie)
		counter.summaries, counter.costs, counter.pages = 0, 0, 0
		summary := get("/summary"+query, cookie)
		if counter.pages != 0 || counter.summaries != 1 || (counter.costs == 1) != (cookie == f.rootCookie) {
			t.Fatalf("summary counts %+v", counter)
		}
		for _, key := range []string{"modelOptions", "aggregates", "costSummary"} {
			if !reflect.DeepEqual(summary[key], all[key]) {
				t.Fatalf("summary mismatch %s", key)
			}
		}
		if _, exists := summary["records"]; exists {
			t.Fatal("summary read records")
		}
		if cookie != f.rootCookie && summary["costSummary"] != nil {
			t.Fatal("tenant cost")
		}
		key := summary["aggregates"].([]any)[0].(map[string]any)["model"].(string)
		if cookie != f.rootCookie {
			series := get(batch+"model&groupId="+url.QueryEscape(key), cookie)["series"].([]any)
			if len(series) != 1 {
				t.Fatalf("tier merge %+v", series)
			}
			row := series[0].(map[string]any)
			if row["modelDisplayName"] != "GPT Image 2" || row["groupId"] != key || row["bucketStart"] != "2026-12-01T00:00:00" {
				t.Fatal(row)
			}
			for field, want := range map[string]float64{"requests": 2, "inputTokens": 12, "outputTokens": 4, "cacheReadTokens": 6, "cacheCreationTokens": 2, "creditsMicro": 10, "latencyMsSum": 14} {
				if row[field] != want {
					t.Errorf("%s: %+v", field, row)
				}
			}
			for _, raw := range summary["aggregates"].([]any) {
				agg := raw.(map[string]any)
				records := get("/records"+query+"&model="+url.QueryEscape(agg["model"].(string)), cookie)["records"].([]any)
				if float64(len(records)) != agg["requests"] {
					t.Fatalf("model key mismatch %v", agg)
				}
			}
		}
		records := get("/records"+query+"&limit=1", cookie)
		if _, exists := records["aggregates"]; exists || !reflect.DeepEqual(records["records"], all["records"]) || records["nextCursor"] != all["nextCursor"] {
			t.Fatal(records)
		}
		next := get("/records"+query+"&limit=1&cursor="+url.QueryEscape(records["nextCursor"].(string)), cookie)
		if reflect.DeepEqual(next["records"], records["records"]) || counter.summaries != 1 || counter.pages < 2 {
			t.Fatalf("pagination %+v", counter)
		}
	}
	for dimension, want := range map[string]int{"team": 2, "model": 4, "user&teamId=" + f.team.ID + "&granularity=total": 2} {
		if rows := get(batch+dimension, f.rootCookie)["series"].([]any); len(rows) != want {
			t.Fatalf("%s: %+v", dimension, rows)
		}
	}
	members := get(batch+"user&granularity=total&userId="+f.admin.ID, f.memberCookie)["series"].([]any)
	if len(members) != 1 || members[0].(map[string]any)["groupId"] != f.member.ID || members[0].(map[string]any)["requests"] != float64(3) {
		t.Fatal(members)
	}
	for path, status := range map[string]int{batch + "team": 403, batch + "model&teamId=" + f.otherTeam.ID: 403, "/records?teamId=" + f.otherTeam.ID: 403, "/summary?teamId=" + f.otherTeam.ID: 403, "/series/batch?groupBy=model": 400, batch + "model&granularity=total": 400, batch + "user&groupId=no": 400, "/records?cursor=broken": 400} {
		if rec := f.do("GET", "/console/api/usage"+path, f.memberCookie, ""); rec.Code != status {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

func TestConsoleDeviceScopesAndDashboard(t *testing.T) {
	f := newTenantFixture(t)
	installDisplayModels(t, f.apiFixture)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	f.deps.Now = func() time.Time { return now }
	used := now.Add(-time.Minute)
	var otherID string
	for _, uid := range []string{f.member.ID, f.member.ID, f.admin.ID, f.other.ID} {
		id := uuid.NewString()
		if uid == f.other.ID {
			otherID = id
		}
		if err := f.store.CreateDeviceToken(ctx, store.DeviceTokenRecord{ID: id, UserID: uid, Name: "demo", TokenHash: crypto.HashToken(id), CreatedAt: used, LastUsedAt: &used}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path, cookie string) map[string]any {
		t.Helper()
		rec := f.do("GET", "/console/api"+path, cookie, "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		return dataOf(t, rec)
	}
	first := get("/devices?limit=1", f.memberCookie)
	second := get("/devices?limit=1&cursor="+url.QueryEscape(first["nextCursor"].(string)), f.memberCookie)
	if len(first["devices"].([]any)) != 1 || second["nextCursor"] != nil || reflect.DeepEqual(first["devices"], second["devices"]) {
		t.Fatal(first, second)
	}
	if rows := get("/devices?id="+otherID, f.memberCookie)["devices"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	if rows := get("/devices?id="+otherID, f.rootCookie)["devices"].([]any); len(rows) != 1 {
		t.Fatal(rows)
	}
	own := get("/devices/stats?includeTeams=1&userId="+f.other.ID, f.memberCookie)
	if own["total"] != float64(2) || own["recentlyActive"] != float64(2) || len(own["teams"].([]any)) != 0 {
		t.Fatal(own)
	}
	stats := get("/devices/stats?includeTeams=1&includeDaily=1&teamId="+f.team.ID, f.rootCookie)
	if stats["total"] != float64(3) || stats["teams"].([]any)[0].(map[string]any)["teamId"] != f.team.ID || stats["daily"].([]any)[0].(map[string]any)["active"] != float64(3) {
		t.Fatal(stats)
	}
	for i := range 2 {
		id := uuid.NewString()
		if err := f.store.CreateQuotaRequest(ctx, store.QuotaRequestRecord{ID: id, TeamID: f.team.ID, RequestedBy: f.admin.ID, AmountCredits: "5", Reason: "fixture", CreatedAt: used}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := f.store.ReviewQuotaRequest(ctx, id, f.root.ID, "reject", "fixture", now); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, model := range []string{"m6", "m5", "m4", "m3", "m2", "m1", "m0"} {
		if err := f.store.InsertUsage(ctx, store.UsageRecord{ID: uuid.NewString(), RequestID: uuid.NewString(), UserID: f.member.ID, TeamID: f.team.ID, Model: model, Status: store.UsageStatusOk, CreatedAt: now.Add(-time.Duration(i) * time.Minute), CreditsMicro: 10}); err != nil {
			t.Fatal(err)
		}
	}
	dash := get("/ops/dashboard?period=7d", f.rootCookie)
	if len(dash["quota"].([]any)) != 1 || len(dash["devices"].([]any)) != 1 || len(dash["models"].([]any)[0].(map[string]any)["routes"].([]any)) != 0 {
		t.Fatal(dash)
	}
	if len(dash["modelSeries"].([]any)) != 6 || dash["aggregates"].([]any)[0].(map[string]any)["model"] != "m0" || dash["modelSeries"].([]any)[5].(map[string]any)["groupId"] != "m5" {
		t.Fatal(dash)
	}
	if rec := f.do("GET", "/console/api/ops/dashboard", f.adminCookie, ""); rec.Code != 403 {
		t.Fatal(rec.Code)
	}
	if rec := f.do("GET", "/console/api/ops/dashboard?period=1d", f.rootCookie, ""); rec.Code != 400 {
		t.Fatal(rec.Code)
	}
}
