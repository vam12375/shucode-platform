package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testMediaProjectChecks(t *testing.T, ctx context.Context, s PlatformStore) {
	team, user := postpaidFixture(t, ctx, s, "media-checks")
	record := testTeamAsset(user.ID, 840, time.Now(), 7)
	if _, _, err := s.CommitTeamAsset(ctx, team.ID, record, 7); err != nil {
		t.Fatal(err)
	}
	key := "media:project:" + team.ID + ":" + uuid.NewString()
	snapshot, err := json.Marshal(map[string]any{"teamId": team.ID, "teamAssetArchives": []map[string]string{{"teamAssetId": record.ID, "status": "saved"}}})
	if err != nil {
		t.Fatal(err)
	}
	due := func(want bool) MediaProjectCheck {
		t.Helper()
		rows, err := s.ListDueMediaProjectChecks(ctx, time.Now().Add(time.Second), 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Key == key {
				if !want || !sameJSONBytes(row.Value, snapshot) {
					t.Fatalf("unexpected snapshot %s", row.Value)
				}
				return row
			}
		}
		if want {
			t.Fatal("expected project to be due")
		}
		return MediaProjectCheck{}
	}
	schedule := func(row MediaProjectCheck, next time.Time) {
		t.Helper()
		if err := s.ScheduleMediaProjectCheck(ctx, key, row.Generation, next); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetConfigValue(ctx, key, snapshot); err != nil {
		t.Fatal(err)
	}
	before := due(true)
	if ok, err := s.CompareAndSwapConfigValue(ctx, key, snapshot, snapshot); err != nil || !ok {
		t.Fatal(ok, err)
	}
	schedule(before, time.Time{})
	current := due(true)
	schedule(current, time.Now().Add(time.Hour))
	due(false)

	request, err := s.RequestTeamAssetDeletion(ctx, team.ID, user.ID, record.ID, uuid.NewString(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReviewTeamAssetDeletion(ctx, team.ID, user.ID, request.ID, "approve", time.Now()); err != nil {
		t.Fatal(err)
	}
	schedule(current, time.Time{})
	afterDeletion := due(true)
	schedule(afterDeletion, time.Time{})
	due(false)
	// 已移出队列的项目可再次唤醒；旧 worker 手中的版本不能把新入队记录删除。
	if err := s.SetConfigValue(ctx, key, snapshot); err != nil {
		t.Fatal(err)
	}
	schedule(afterDeletion, time.Time{})
	schedule(due(true), time.Time{})
	due(false)
}

// 大量升级前的项目排队时，新创建的工作与历史回填各有批次，项目写入也会把已有回填转为实时检查。
func TestPostgresMediaProjectBackfillSharesWorker(t *testing.T) {
	ctx := context.Background()
	pg := NewIntegrationPostgres(t).(*PostgresStore)
	for i := range 3 {
		key := "media:project:team:old-" + string(rune('a'+i))
		if err := pg.SetConfigValue(ctx, key, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pg.pool.Exec(ctx, `UPDATE media_project_checks SET backfill=true`); err != nil {
		t.Fatal(err)
	}
	immediate := "media:project:team:new"
	if err := pg.SetConfigValue(ctx, immediate, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	rows, err := pg.ListDueMediaProjectChecks(ctx, time.Now().Add(time.Second), 1)
	if err != nil || len(rows) != 2 || rows[0].Key != immediate {
		t.Fatalf("新任务或首次回填被阻塞: %+v %v", rows, err)
	}
	if err := pg.ScheduleMediaProjectCheck(ctx, immediate, rows[0].Generation, time.Time{}); err != nil {
		t.Fatal(err)
	}
	promoted := rows[1]
	if ok, err := pg.CompareAndSwapConfigValue(ctx, promoted.Key, []byte(`{}`), []byte(`{"status":"queued"}`)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := pg.ScheduleMediaProjectCheck(ctx, promoted.Key, promoted.Generation, time.Time{}); err != nil {
		t.Fatal(err)
	}
	rows, err = pg.ListDueMediaProjectChecks(ctx, time.Now().Add(time.Second), 1)
	if err != nil || len(rows) != 2 || rows[0].Key != promoted.Key {
		t.Fatalf("活动项目未提升到实时批次: %+v %v", rows, err)
	}
}
