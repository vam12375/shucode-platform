package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestMediaAssetLastSlot(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		s, closeStore := newMemoryForTest(t)
		defer closeStore()
		checkMediaAssetLastSlot(t, s)
	})
	t.Run("postgres", func(t *testing.T) {
		checkMediaAssetLastSlot(t, NewIntegrationPostgres(t))
	})
}

func checkMediaAssetLastSlot(t *testing.T, s PlatformStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const limit = 10000
	const clients = 16
	team := uuid.NewString()
	if pg, ok := s.(*PostgresStore); ok {
		if _, err := pg.pool.Exec(ctx, `INSERT INTO media_assets(team_id,asset_id,payload)
			SELECT $1,i::text,jsonb_build_object('id',i::text) FROM generate_series(1,9999) i`, team); err != nil {
			t.Fatal(err)
		}
	} else {
		for i := 1; i < limit; i++ {
			id := fmt.Sprint(i)
			if ok, _, err := s.InsertMediaAssetIfAbsent(ctx, team, id, []byte(`{"id":"`+id+`"}`), limit); err != nil || !ok {
				t.Fatal(id, ok, err)
			}
		}
	}
	type attempt struct {
		id       string
		created  bool
		existing []byte
		err      error
	}
	run := func(sameID string) <-chan attempt {
		start := make(chan struct{})
		results := make(chan attempt, clients)
		for range clients {
			go func() {
				id := sameID
				if id == "" {
					id = uuid.NewString()
				}
				<-start
				ok, existing, err := s.InsertMediaAssetIfAbsent(ctx, team, id, []byte(`{"id":"`+id+`"}`), limit)
				results <- attempt{id, ok, existing, err}
			}()
		}
		close(start)
		return results
	}
	results := run("")
	winner := ""
	for range clients {
		r := <-results
		if r.created && r.err == nil && winner == "" {
			winner = r.id
		} else if r.created || !errors.Is(r.err, ErrMediaAssetLimit) {
			t.Fatalf("最后一个名额争用异常 %+v", r)
		}
	}
	if winner == "" {
		t.Fatal("没有成功写入的资产")
	}
	payload := []byte(`{"id":"` + winner + `"}`)
	results = run(winner)
	for range clients {
		if r := <-results; r.created || r.err != nil || !sameJSONBytes(r.existing, payload) {
			t.Fatalf("满额重放 %+v", r)
		}
	}
	tombstone := []byte(`{"id":"` + winner + `","deletedAt":"2026-12-17T08:00:00Z"}`)
	if ok, err := s.CompareAndSwapMediaAsset(ctx, team, winner, payload, tombstone, limit); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := s.DeleteActiveMediaAsset(ctx, team, winner); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.InsertMediaAssetIfAbsent(ctx, team, "extra", []byte(`{"id":"extra"}`), limit); !errors.Is(err, ErrMediaAssetLimit) {
		t.Fatal("墓碑不能释放名额", err)
	}
	if err := s.DeleteActiveMediaAsset(ctx, team, "1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.CompareAndSwapMediaAsset(ctx, team, "extra", nil, []byte(`{"id":"extra"}`), limit); err != nil || !ok {
		t.Fatal("物理删除后不能复用名额", ok, err)
	}
	if n, err := s.CountMediaAssets(ctx, team); n != limit || err != nil {
		t.Fatal(n, err)
	}
	if items, err := s.ListMediaAssets(ctx, team, true); len(items) != limit || err != nil {
		t.Fatal(len(items), err)
	}
	if ok, err := s.CompareAndSwapConfigValue(ctx, mediaAssetsKeyPrefix+team, nil, []byte("[]")); ok || err == nil {
		t.Fatal("旧数组不能绕过资产表")
	}
}

func TestAtomicUsageRollupAndRetry(t *testing.T) {
	ctx := t.Context()
	s := NewIntegrationPostgres(t).(*PostgresStore)
	other, err := NewPostgres(ctx, s.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Dispose(ctx)
	team, user := postpaidFixture(t, ctx, s, "rollup-retry")
	id := uuid.NewString()
	if decision, err := s.AdmitUsage(ctx, ReserveQuotaInput{ID: id, TeamID: team.ID, UserID: user.ID, RequestID: id}); err != nil || decision != ReserveReserved {
		t.Fatal(decision, err)
	}
	at := time.Date(2026, 11, 4, 16, 0, 0, 0, time.UTC)
	record := UsageRecord{ID: uuid.NewString(), RequestID: id, UserID: user.ID, TeamID: team.ID, CreatedAt: at, Model: "test", UpstreamModel: "test", Status: UsageStatusOk, InputTokens: 120, OutputTokens: 30, CreditsMicro: 17}
	if _, err := s.pool.Exec(ctx, `ALTER TABLE usage_hourly_rollup_shards ADD CONSTRAINT failwrite CHECK(false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	var failure *pgconn.PgError
	if err := s.SettleReservation(ctx, id, record); !errors.As(err, &failure) || failure.ConstraintName != "failwrite" {
		t.Fatal(err)
	}
	var intact bool
	if err := other.pool.QueryRow(ctx, `SELECT used_credits=0 AND NOT EXISTS (SELECT FROM usage_records)
		AND NOT EXISTS (SELECT FROM usage_hourly_rollups) FROM teams WHERE id=$1`, team.ID).Scan(&intact); err != nil || !intact {
		t.Fatal("分片失败应回滚整笔结算", err)
	}
	if _, err := s.pool.Exec(ctx, `ALTER TABLE usage_hourly_rollup_shards DROP CONSTRAINT failwrite`); err != nil {
		t.Fatal(err)
	}
	for _, writer := range []*PostgresStore{other, s} {
		if err := writer.SettleReservation(ctx, id, record); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.pool.QueryRow(ctx, `SELECT used_credits=0.00000017 AND (SELECT count(*) FROM usage_records)=1 FROM teams WHERE id=$1`, team.ID).Scan(&intact); err != nil || !intact {
		t.Fatal("重试必须只计费一次", err)
	}
	// 晚到的上个上海自然日记录不能归入本日。
	record.ID, record.RequestID, record.CreatedAt = uuid.NewString(), uuid.NewString(), at.Add(-time.Second)
	if err := s.InsertUsage(ctx, record); err != nil {
		t.Fatal(err)
	}
	rows, err := other.AggregateUsageSeries(ctx, UsageFilter{}, SeriesGranularityDay)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, rows, []UsageSeriesRow{
		{BucketStart: "2026-11-04T00:00:00", Requests: 1, InputTokens: 120, OutputTokens: 30, CreditsMicro: 17},
		{BucketStart: "2026-11-05T00:00:00", Requests: 1, InputTokens: 120, OutputTokens: 30, CreditsMicro: 17},
	}, "跨实例、跨上海日界的全局汇总")
}

func TestBillingTeamLockAllowsAssetForeignKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := NewIntegrationPostgres(t).(*PostgresStore)
	team, user := postpaidFixture(t, ctx, s, "lock")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := lockActiveTeam(ctx, tx, team.ID); err != nil {
		t.Fatal(err)
	}
	if _, created, err := s.CommitTeamAssetForActiveMember(ctx, team.ID, testTeamAsset(user.ID, 1, time.Now().UTC(), 7), 10); err != nil || !created {
		t.Fatal(created, err)
	}
	for _, clause := range []string{"FOR NO KEY UPDATE", "FOR UPDATE"} {
		var failure *pgconn.PgError
		_, err := s.pool.Exec(ctx, "SELECT id FROM teams WHERE id=$1 "+clause+" NOWAIT", team.ID)
		if !errors.As(err, &failure) || failure.Code != "55P03" {
			t.Fatalf("锁 %s 应与准入互斥 %v", clause, err)
		}
	}
}

// 已通过活性检查的素材操作必须先于停用提交。停用完成后新归档立即被拒。
func TestTeamAssetBlocksDisableButNotBilling(t *testing.T) {
	ctx := t.Context()
	s := NewIntegrationPostgres(t).(*PostgresStore)
	team, user := postpaidFixture(t, ctx, s, "asset-disable")
	tx, _, _, err := s.beginTeamAssetActor(ctx, team.ID, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := s.pool.Exec(ctx, `SELECT id FROM teams WHERE id=$1 FOR NO KEY UPDATE NOWAIT`, team.ID); err != nil {
		t.Fatal(err)
	}
	var conflict *pgconn.PgError
	if _, err := s.pool.Exec(ctx, `SELECT id FROM teams WHERE id=$1 FOR UPDATE NOWAIT`, team.ID); !errors.As(err, &conflict) || conflict.Code != "55P03" {
		t.Fatalf("停用锁未互斥 %v", err)
	}
	now := time.Now().UTC()
	wait, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if _, err := s.UpdateTeam(wait, team.ID, UpdateTeamPatch{HasDisabled: true, DisabledAt: &now}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("停用应阻塞至素材提交 %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTeam(ctx, team.ID, UpdateTeamPatch{HasDisabled: true, DisabledAt: &now}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CommitTeamAssetForActiveMember(ctx, team.ID, testTeamAsset(user.ID, 1, now, 1), 10); !errors.Is(err, ErrTeamAssetForbidden) {
		t.Fatal(err)
	}
}
