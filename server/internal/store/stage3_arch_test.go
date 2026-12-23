package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestUsageRollupShardIDDistribution(t *testing.T) {
	seen := map[int16]int{}
	for i := range 256 {
		id := usageRollupShardID(UsageRecord{RequestID: fmt.Sprintf("req-%d", i)})
		if id < 0 || id >= usageRollupShardCount {
			t.Fatalf("shard out of range: %d", id)
		}
		seen[id]++
	}
	if len(seen) < 16 {
		t.Fatalf("expected sharding across buckets, got only %d distinct shards", len(seen))
	}
}

func TestStreamUsageCSVCursorBatching(t *testing.T) {
	s, closeStore := newMemoryForTest(t)
	defer closeStore()
	ctx := context.Background()
	user := mustUser(t, ctx, s, "stream-csv@test.local")
	team, err := s.CreateTeam(ctx, CreateTeamInput{Name: "CSV流式团队", QuotaCredits: "100"})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	const totalRows = 11
	for i := range totalRows {
		// 故意让部分记录共享相同 CreatedAt，验证 (created_at, id) 复合游标不漏行不重行。
		at := base.Add(time.Duration(i/3) * time.Second)
		if err := s.InsertUsage(ctx, UsageRecord{
			ID:            fmt.Sprintf("00000000-0000-4000-8000-%012d", 2000+i),
			RequestID:     fmt.Sprintf("csv-stream-%02d", i),
			UserID:        user.ID,
			TeamID:        team.ID,
			Model:         "csv-model",
			UpstreamModel: "up-csv",
			CreditsMicro:  int64(i + 1),
			Status:        UsageStatusOk,
			CreatedAt:     at,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var batches int
	var streamed []UsageCSVRow
	count, err := s.StreamUsageCSV(ctx, UsageFilter{TeamID: team.ID}, 100, true, 3, func(batch UsageCSVBatch) error {
		batches++
		if batch.Count != totalRows || batch.Truncated {
			t.Fatalf("unexpected count=%d truncated=%v", batch.Count, batch.Truncated)
		}
		streamed = append(streamed, batch.Rows...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != totalRows || len(streamed) != totalRows {
		t.Fatalf("got count=%d len=%d want %d", count, len(streamed), totalRows)
	}
	if batches != 4 {
		t.Fatalf("expected 4 cursor batches for 11 rows / batch 3, got %d", batches)
	}
	listed, err := s.ListUsageCSV(ctx, UsageFilter{TeamID: team.ID}, 100, true)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, streamed, listed, "StreamUsageCSV 结果必须与 ListUsageCSV 严格一致")

	// 验证 max 上限在跨批时准确截断。
	var capped []UsageCSVRow
	capCount, err := s.StreamUsageCSV(ctx, UsageFilter{TeamID: team.ID}, 5, false, 2, func(batch UsageCSVBatch) error {
		if batch.Count != 5 || !batch.Truncated {
			t.Fatalf("unexpected count=%d truncated=%v", batch.Count, batch.Truncated)
		}
		capped = append(capped, batch.Rows...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if capCount != 5 || len(capped) != 5 {
		t.Fatalf("capped count=%d len=%d want 5", capCount, len(capped))
	}
}

func TestMediaRelationalTablesMemory(t *testing.T) {
	s, closeStore := newMemoryForTest(t)
	defer closeStore()
	testMediaRelationalTables(t, s)
}

func TestMediaRelationalTablesPostgres(t *testing.T) {
	baseURL := os.Getenv("TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("未设置 TEST_DATABASE_URL，跳过 Postgres 媒体关系表测试")
	}
	s, closeStore := newPostgresForTest(t, baseURL, os.Getenv("TEST_MIGRATIONS_DIR"))
	defer closeStore()
	testMediaRelationalTables(t, s)
}

func testMediaRelationalTables(t *testing.T, s PlatformStore) {
	t.Run("portrait usage projection", func(t *testing.T) {
		team := uuid.NewString()
		ctx := context.Background()
		for _, payload := range []string{`{"status":"done","canvas":{"portraitKey":"abc","modelId":"v","prompt":"private"},"portraitName":"夏"}`, `{"status":"queued","agentGeneration":{"portraitKey":"def","entry":"batch","modelId":"b","requestId":"operation"}}`, `{"status":"done","canvas":{"modelId":"v"}}`} {
			if ok, err := s.CompareAndSwapMediaProject(ctx, team, uuid.NewString(), nil, []byte(payload)); err != nil || !ok {
				t.Fatal(err)
			}
		}
		rows, err := s.ListPortraitUsage(ctx, team)
		if err != nil || len(rows) != 2 || rows[0].Entry != "batch" || rows[0].RequestID != "operation" || rows[1].Name != "夏" || rows[1].Key != "abc" {
			t.Fatal(err, rows)
		}
	})

	t.Helper()
	ctx := context.Background()
	team := uuid.NewString()
	p1ID := uuid.NewString()
	p2ID := uuid.NewString()
	p1 := []byte(fmt.Sprintf(`{"id":%q,"teamId":%q,"status":"queued","version":1}`, p1ID, team))
	p2 := []byte(fmt.Sprintf(`{"id":%q,"teamId":%q,"status":"running","version":1}`, p2ID, team))

	ok, err := s.CompareAndSwapMediaProject(ctx, team, p1ID, nil, p1)
	if err != nil || !ok {
		t.Fatalf("insert p1: ok=%v err=%v", ok, err)
	}
	ok, err = s.CompareAndSwapMediaProject(ctx, team, p1ID, nil, p1)
	if err != nil || ok {
		t.Fatalf("duplicate insert p1 should fail: ok=%v err=%v", ok, err)
	}
	ok, err = s.CompareAndSwapMediaProject(ctx, team, p2ID, nil, p2)
	if err != nil || !ok {
		t.Fatalf("insert p2: ok=%v err=%v", ok, err)
	}
	projects, err := s.ListMediaProjects(ctx, team)
	if err != nil || len(projects) != 2 {
		t.Fatalf("list projects: len=%d err=%v", len(projects), err)
	}
	p1v2 := []byte(fmt.Sprintf(`{"id":%q,"teamId":%q,"status":"succeeded","version":2}`, p1ID, team))
	ok, err = s.CompareAndSwapMediaProject(ctx, team, p1ID, p1, p1v2)
	if err != nil || !ok {
		t.Fatalf("cas p1->v2: ok=%v err=%v", ok, err)
	}
	gotP1, err := s.GetMediaProject(ctx, team, p1ID)
	if err != nil || !sameJSONBytes(gotP1, p1v2) {
		t.Fatalf("get p1: got=%s err=%v", gotP1, err)
	}

	assetID := uuid.NewString()
	reqID := uuid.NewString()
	asset1, _ := json.Marshal(map[string]any{
		"id":   assetID,
		"name": "hero.png",
		"kind": "image",
		"mime": "image/png",
		"size": 1024,
	})
	inserted, existing, err := s.InsertMediaAssetIfAbsent(ctx, team, assetID, asset1, 2)
	if err != nil || !inserted || len(existing) != 0 {
		t.Fatalf("insert asset1: inserted=%v existing=%s err=%v", inserted, existing, err)
	}
	inserted, existing, err = s.InsertMediaAssetIfAbsent(ctx, team, assetID, asset1, 2)
	if err != nil || inserted || !sameJSONBytes(existing, asset1) {
		t.Fatalf("idempotent insert asset1: inserted=%v existing=%s err=%v", inserted, existing, err)
	}
	assetWithDel, _ := json.Marshal(map[string]any{
		"id":   assetID,
		"name": "hero.png",
		"kind": "image",
		"mime": "image/png",
		"size": 1024,
		"deletionRequests": []map[string]any{
			{"id": reqID, "assetId": assetID, "status": "pending"},
		},
	})
	ok, err = s.CompareAndSwapMediaAsset(ctx, team, assetID, asset1, assetWithDel, 0)
	if err != nil || !ok {
		t.Fatalf("cas asset deletion request: ok=%v err=%v", ok, err)
	}
	foundAssetID, foundPayload, err := s.FindMediaAssetByDeletionRequest(ctx, team, reqID)
	if err != nil || foundAssetID != assetID || !sameJSONBytes(foundPayload, assetWithDel) {
		t.Fatalf("find by deletion request: id=%s err=%v", foundAssetID, err)
	}
	if err := s.DeleteActiveMediaAsset(ctx, team, assetID); err != nil {
		t.Fatal(err)
	}
	afterDel, err := s.GetMediaAsset(ctx, team, assetID)
	if err != nil || len(afterDel) != 0 {
		t.Fatalf("expected deleted asset to be absent, got %s %v", afterDel, err)
	}
}
