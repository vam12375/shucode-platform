package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMediaUsageMigrationRoundTrip(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("未设置 TEST_DATABASE_URL")
	}
	dir := os.Getenv("TEST_MIGRATIONS_DIR")
	if dir == "" {
		dir = "../../migrations"
	}
	previous := t.TempDir()
	names, err := listMigrationFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if name >= "0052" {
			break
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(previous, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, closeStore := newPostgresForTest(t, url, previous)
	defer closeStore()
	ctx := t.Context()
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query string, args ...any) {
		t.Helper()
		var ok bool
		if err := conn.QueryRow(ctx, query, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v", query, err)
		}
	}
	upgrade := func() {
		t.Helper()
		if err := RunMigrations(ctx, conn.Conn(), dir, nil); err != nil {
			t.Fatal(err)
		}
	}
	team, user := postpaidFixture(t, ctx, s, "upgrade")
	exec(`INSERT INTO platform_config(key,value,updated_at) VALUES
		('media:project:t:a','{"id":"a","teamId":"t","status":"queued"}',now()),
		('media:project:t:b','{"id":"b","teamId":"t","status":"running"}',now()),
		('media:projects:v1','["media:project:t:b","media:project:t:a"]',now()),
		('media:assets:t','[{"id":"first"},{"id":"first"}]',now());
		INSERT INTO usage_hourly_rollups(bucket_start,requests) VALUES ('2026-12-01T12:00Z',1)`)
	var logged []string
	if err := RunMigrations(ctx, conn.Conn(), dir, func(s string) { logged = append(logged, s) }); err == nil || len(logged) != 0 {
		t.Fatalf("重复资产必须阻止整组提交 %v %v", err, logged)
	}
	check(`SELECT to_regclass('usage_hourly_rollup_shards') IS NULL AND to_regclass('team_asset_quotas') IS NULL
		AND NOT EXISTS(SELECT FROM platform_migrations WHERE name>='0052') AND (SELECT count(*) FROM media_project_checks)=2
		AND (SELECT jsonb_array_length(value) FROM platform_config WHERE key='media:assets:t')=2`)
	exec(`UPDATE platform_config SET value='[{"id":"first"},{"id":"gone","deletedAt":"yesterday"}]' WHERE key='media:assets:t'`)
	upgrade()
	upgrade()
	if _, err := conn.Exec(ctx, `UPDATE teams SET team_asset_revision=team_asset_revision+1 WHERE id=$1`, team.ID); err == nil {
		t.Fatal("旧配额写入未被拦截")
	}
	if _, err := conn.Exec(ctx, `INSERT INTO platform_config(key,value,updated_at) VALUES ('media:assets:t','[]',now())`); err == nil {
		t.Fatal("旧资产写入未被拦截")
	}
	// 同小时旧网关仍写父表，新网关写分片，必须合并读取且只统计一次。
	exec(`INSERT INTO usage_hourly_rollups(bucket_start,requests) VALUES ('2026-12-01T12:00Z',1)
		ON CONFLICT(bucket_start) DO UPDATE SET requests=usage_hourly_rollups.requests+1`)
	at := time.Date(2026, 12, 1, 12, 1, 0, 0, time.UTC)
	if err := s.InsertUsage(ctx, UsageRecord{ID: uuid.NewString(), RequestID: uuid.NewString(), TeamID: team.ID, UserID: user.ID, Model: "model", UpstreamModel: "model", CreditsMicro: 15, Status: UsageStatusOk, CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.CommitTeamAsset(ctx, team.ID, testTeamAsset(user.ID, 2, at, 5), 10); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, _, err := s.InsertMediaAssetIfAbsent(ctx, "t", "new", []byte(`{"id":"new"}`), 3); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.CompareAndSwapMediaProject(ctx, "t", "c", nil, []byte(`{"id":"c","teamId":"t","status":"running"}`)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	exec(`UPDATE media_project_checks SET generation=777,due_at='2027-01-01' WHERE project_key='media:project:t:b'`)
	verify := func() {
		t.Helper()
		check(`SELECT (SELECT sum(requests) FROM usage_hourly_rollups)=3
			AND (SELECT sum(credits_micro) FROM usage_hourly_rollups)=15
			AND (SELECT count(*) FROM media_project_checks)=3
			AND (SELECT generation FROM media_project_checks WHERE project_key='media:project:t:b')=777
			AND (SELECT array_agg(project_id ORDER BY seq) FROM media_projects)=ARRAY['b','a','c']
			AND (SELECT asset_count FROM media_asset_counts WHERE team_id='t')=3
			AND (SELECT count(*) FROM media_assets WHERE deleted_at='')=2
			AND (SELECT used_bytes=5 AND revision=1 FROM team_asset_quotas WHERE team_id=$1)`, team.ID)
	}
	verify()
	down, err := os.ReadFile(filepath.Join(dir, "rollback", "0055_to_0051.sql"))
	if err != nil {
		t.Fatal(err)
	}
	exec(string(down))
	check(`SELECT (SELECT requests=3 AND credits_micro=15 FROM usage_hourly_rollups)
		AND (SELECT value='["media:project:t:b","media:project:t:a","media:project:t:c"]' FROM platform_config WHERE key='media:projects:v1')
		AND (SELECT value='[{"id":"first"},{"id":"gone","deletedAt":"yesterday"},{"id":"new"}]' FROM platform_config WHERE key='media:assets:t')
		AND (SELECT team_asset_used_bytes=5 AND team_asset_revision=1 FROM teams WHERE id=$1)`, team.ID)
	exec(`UPDATE platform_config SET value=value||'{"version":2}' WHERE key='media:project:t:a'`)
	upgrade()
	verify()
	check(`SELECT version=2 FROM media_projects WHERE project_id='a'`)
}

// 早期开发库已执行视图版 0052..0054。模拟同一小时分片写入过多、另一个小时缺失，另有仅存汇总的历史桶。
func TestUpgradeAsyncUsageView(t *testing.T) {
	s := NewIntegrationPostgres(t).(*PostgresStore)
	ctx := t.Context()
	team, user := postpaidFixture(t, ctx, s, "old-view")
	for hour := range 2 {
		if err := s.InsertUsage(ctx, UsageRecord{ID: uuid.NewString(), RequestID: uuid.NewString(), TeamID: team.ID, UserID: user.ID, Model: "model", UpstreamModel: "model", CreditsMicro: 5, Status: UsageStatusOk, CreatedAt: time.Date(2026, 12, 1, hour, 1, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `
		ALTER TABLE usage_hourly_rollup_shards NO INHERIT usage_hourly_rollups;
		DROP TABLE usage_hourly_rollups;
		CREATE VIEW usage_hourly_rollups AS SELECT bucket_start,sum(requests) AS requests FROM usage_hourly_rollup_shards GROUP BY bucket_start;
		UPDATE usage_hourly_rollup_shards SET requests=30;
		DELETE FROM usage_hourly_rollup_shards WHERE bucket_start='2026-12-01T01:00Z';
		INSERT INTO usage_hourly_rollup_shards(bucket_start,shard_id,requests) VALUES('2024-01-01',0,10);
		DROP TRIGGER media_asset_count_change ON media_assets;
		DROP FUNCTION count_media_asset_change();
		DROP TABLE media_asset_counts;
		DROP TRIGGER reject_legacy_asset_quota_write ON teams;
		DROP FUNCTION reject_legacy_asset_quota_write();
		ALTER TABLE platform_config DROP CONSTRAINT media_keys_migrated;
		DELETE FROM platform_migrations WHERE name='0055_atomic_media_and_usage.sql'`); err != nil {
		t.Fatal(err)
	}
	dir := os.Getenv("TEST_MIGRATIONS_DIR")
	if dir == "" {
		dir = "../../migrations"
	}
	if err = RunMigrations(ctx, conn.Conn(), dir, nil); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err = conn.QueryRow(ctx, `SELECT sum(requests)=12 AND sum(credits_micro)=10 AND count(*)=3 FROM usage_hourly_rollups`).Scan(&ok); err != nil || !ok {
		t.Fatal(ok, err)
	}
}
