package store

import (
	"context"
	"testing"
	"time"
)

func TestStage2StoreOptimizationsMemory(t *testing.T) {
	s, closer := newMemoryForTest(t)
	defer closer()
	runStage2StoreOptimizations(t, context.Background(), s)
}

func TestStage2StoreOptimizationsPostgres(t *testing.T) {
	runStage2StoreOptimizations(t, context.Background(), NewIntegrationPostgres(t))
}

func runStage2StoreOptimizations(t *testing.T, ctx context.Context, s PlatformStore) {
	t.Helper()

	root, err := s.CreateUser(ctx, UserInput{
		Email: "stage2-root@test.local", PasswordHash: "secret-hash-1", DisplayName: "Root", Role: RoleRoot,
	})
	if err != nil {
		t.Fatalf("CreateUser root: %v", err)
	}
	user, err := s.CreateUser(ctx, UserInput{
		Email: "stage2-user@test.local", PasswordHash: "secret-hash-2", DisplayName: "User", Role: RoleUser,
	})
	if err != nil {
		t.Fatalf("CreateUser user: %v", err)
	}
	team, err := s.CreateTeam(ctx, CreateTeamInput{Name: "stage2-team", QuotaCredits: "100.00000000"})
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if err := s.AddMember(ctx, team.ID, user.ID, MemberRoleAdmin); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	// 1. 列表接口不返回 password_hash。
	users, err := s.ListUsers(ctx)
	if err != nil || len(users) < 2 {
		t.Fatalf("ListUsers: %v, len=%d", err, len(users))
	}
	for _, u := range users {
		if u.PasswordHash != "" {
			t.Fatalf("ListUsers returned non-empty PasswordHash for %s", u.Email)
		}
	}
	members, err := s.ListMembers(ctx, team.ID)
	if err != nil || len(members) != 1 || members[0].User.PasswordHash != "" {
		t.Fatalf("ListMembers: err=%v members=%+v", err, members)
	}

	// 2. 会话活动时间单调更新，设备使用时间保留 60s 写节流。
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	if err := s.CreateSession(ctx, SessionRecord{
		TokenHash: "sess-throttle-hash", UserID: user.ID,
		CreatedAt: t0, ExpiresAt: t0.Add(time.Hour), LastSeenAt: t0,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	t30 := t0.Add(30 * time.Second)
	if err := s.TouchSession(ctx, "sess-throttle-hash", t30); err != nil {
		t.Fatalf("TouchSession 30s: %v", err)
	}
	if err := s.TouchSession(ctx, "sess-throttle-hash", t0); err != nil {
		t.Fatalf("TouchSession out of order: %v", err)
	}
	sess, err := s.FindSession(ctx, "sess-throttle-hash")
	if err != nil || !sess.LastSeenAt.Equal(t30) {
		t.Fatalf("expected latest TouchSession persisted: got %v want %v (err=%v)", sess.LastSeenAt, t30, err)
	}
	t60 := t0.Add(60 * time.Second)
	if err := s.TouchSession(ctx, "sess-throttle-hash", t60); err != nil {
		t.Fatalf("TouchSession 60s: %v", err)
	}
	sess, err = s.FindSession(ctx, "sess-throttle-hash")
	if err != nil || !sess.LastSeenAt.Equal(t60) {
		t.Fatalf("expected 60s TouchSession persisted: got %v want %v (err=%v)", sess.LastSeenAt, t60, err)
	}

	devID := newUUID()
	if err := s.CreateDeviceToken(ctx, DeviceTokenRecord{
		ID: devID, UserID: user.ID, Name: "dev", Platform: "darwin",
		TokenHash: "dev-throttle-hash", TokenCiphertext: "cipher", TokenHint: "hint", CreatedAt: t0,
	}); err != nil {
		t.Fatalf("CreateDeviceToken: %v", err)
	}
	// 首次 LastUsedAt 为空应立即落库。
	if err := s.TouchDeviceToken(ctx, devID, t0); err != nil {
		t.Fatalf("TouchDeviceToken initial: %v", err)
	}
	// 30s 内再次调用应被节流跳过。
	if err := s.TouchDeviceToken(ctx, devID, t0.Add(30*time.Second)); err != nil {
		t.Fatalf("TouchDeviceToken 30s: %v", err)
	}
	dev, err := s.FindDeviceTokenByID(ctx, devID)
	if err != nil || dev.LastUsedAt == nil || !dev.LastUsedAt.Equal(t0) {
		t.Fatalf("expected 30s TouchDeviceToken throttled: got %v want %v", dev.LastUsedAt, t0)
	}
	// 达到 60s 应更新。
	if err := s.TouchDeviceToken(ctx, devID, t60); err != nil {
		t.Fatalf("TouchDeviceToken 60s: %v", err)
	}
	dev, err = s.FindDeviceTokenByID(ctx, devID)
	if err != nil || dev.LastUsedAt == nil || !dev.LastUsedAt.Equal(t60) {
		t.Fatalf("expected 60s TouchDeviceToken persisted: got %v want %v", dev.LastUsedAt, t60)
	}
	// ListDeviceTokens 不返回敏感凭据。
	listedDevs, err := s.ListDeviceTokens(ctx, user.ID)
	if err != nil || len(listedDevs) != 1 || listedDevs[0].TokenHash != "" || listedDevs[0].TokenCiphertext != "" {
		t.Fatalf("ListDeviceTokens leaked sensitive fields: %+v err=%v", listedDevs, err)
	}

	// 3. ListReleases 不返回 content JSONB。
	if _, err := s.InsertRelease(ctx, InsertReleaseInput{Revision: 101, Content: []byte(`{"big":"payload"}`), PublishedBy: root.ID}); err != nil {
		t.Fatalf("InsertRelease: %v", err)
	}
	rels, err := s.ListReleases(ctx)
	if err != nil || len(rels) == 0 || len(rels[0].Content) != 0 {
		t.Fatalf("ListReleases should omit Content: err=%v rels=%+v", err, rels)
	}

	// 4. ListUsage OmitPriceSnapshot 跳过价格快照。
	if err := s.InsertUsage(ctx, UsageRecord{
		RequestID: "req-omit-snap", UserID: user.ID, TeamID: team.ID,
		Model: "m1", UpstreamModel: "m1", CreditsMicro: 100, Status: UsageStatusOk,
		PriceSnapshot: &UsagePricingSnapshot{SchemaVersion: 1}, CreatedAt: t0,
	}); err != nil {
		t.Fatalf("InsertUsage: %v", err)
	}
	rowsWith, err := s.ListUsage(ctx, UsageFilter{TeamID: team.ID})
	if err != nil || len(rowsWith) != 1 || rowsWith[0].PriceSnapshot == nil {
		t.Fatalf("ListUsage default should include PriceSnapshot: err=%v rows=%+v", err, rowsWith)
	}
	rowsWithout, err := s.ListUsage(ctx, UsageFilter{TeamID: team.ID, OmitPriceSnapshot: true})
	if err != nil || len(rowsWithout) != 1 || rowsWithout[0].PriceSnapshot != nil {
		t.Fatalf("ListUsage OmitPriceSnapshot should be nil: err=%v rows=%+v", err, rowsWithout)
	}

	// 5. GetUpstreamRoute 与 ListPendingQuotaRequests。
	prov, err := s.CreateUpstreamProvider(ctx, CreateUpstreamProviderInput{
		Name: "stage2-p", BaseURL: "https://example.com", Protocol: ProtocolOpenAIChatCompletions,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamProvider: %v", err)
	}
	if _, err := s.UpsertModel(ctx, UpsertModelInput{
		ModelID: "stage2-m", DisplayName: "M", UpstreamModel: "m",
		InputPricePerMtok: "1", OutputPricePerMtok: "1",
	}); err != nil {
		t.Fatalf("UpsertModel: %v", err)
	}
	route, err := s.CreateUpstreamRoute(ctx, CreateUpstreamRouteInput{
		ModelID: "stage2-m", ProviderID: prov.ID, UpstreamModel: "m", Priority: 1, Weight: 10, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamRoute: %v", err)
	}
	gotRoute, err := s.GetUpstreamRoute(ctx, route.ID)
	if err != nil || gotRoute == nil || gotRoute.ID != route.ID || gotRoute.ProviderName != "stage2-p" {
		t.Fatalf("GetUpstreamRoute: got=%+v err=%v", gotRoute, err)
	}

	q1ID, q2ID := newUUID(), newUUID()
	if err := s.CreateQuotaRequest(ctx, QuotaRequestRecord{
		ID: q1ID, TeamID: team.ID, RequestedBy: user.ID, AmountCredits: "10.00000000", Reason: "r1", CreatedAt: t0,
	}); err != nil {
		t.Fatalf("CreateQuotaRequest 1: %v", err)
	}
	if err := s.CreateQuotaRequest(ctx, QuotaRequestRecord{
		ID: q2ID, TeamID: team.ID, RequestedBy: user.ID, AmountCredits: "20.00000000", Reason: "r2", CreatedAt: t0.Add(time.Second),
	}); err != nil {
		t.Fatalf("CreateQuotaRequest 2: %v", err)
	}
	if _, err := s.ReviewQuotaRequest(ctx, q1ID, root.ID, "reject", "no", t0.Add(2*time.Second)); err != nil {
		t.Fatalf("ReviewQuotaRequest: %v", err)
	}
	pending, err := s.ListPendingQuotaRequests(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != q2ID {
		t.Fatalf("ListPendingQuotaRequests: got=%+v err=%v", pending, err)
	}

	// 6. QueryTeamAssets UploadedBy + Tag 过滤。
	assetID, blobID := newUUID(), newUUID()
	if _, _, err := s.CommitTeamAsset(ctx, team.ID, TeamAssetRecord{
		ID: assetID, BlobID: blobID, Name: "clip.mp4", Kind: "video", Mime: "video/mp4",
		Size: 123, CreatedAt: t0, UploadedByID: user.ID, UploadedByName: "User", SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}, 1<<20); err != nil {
		t.Fatalf("CommitTeamAsset: %v", err)
	}
	if err := s.SetTeamAssetTags(ctx, team.ID, user.ID, assetID, []string{"promo", "hd"}); err != nil {
		t.Fatalf("SetTeamAssetTags: %v", err)
	}
	page, err := s.QueryTeamAssets(ctx, team.ID, user.ID, TeamAssetQuery{
		UploadedBy: user.ID, Tag: "promo", Limit: 10,
	})
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != assetID {
		t.Fatalf("QueryTeamAssets UploadedBy+Tag: got=%+v err=%v", page.Records, err)
	}
}
