package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vam12375/shucode-platform/server/internal/crypto"
)

func int64Ptr(v int64) *int64 { return &v }

func TestAPIKeyAdmissionUsageFrom(t *testing.T) {
	now := time.Date(2026, 10, 17, 16, 0, 0, 0, time.UTC)
	limits := APIKeyLimits{ConcurrencyLimit: 2}
	if _, check := limits.admissionUsageFrom(now); check {
		t.Fatal("只有并发限制时不应统计用量")
	}
	for _, tc := range []struct {
		field **int64
		want  time.Time
	}{
		{&limits.Window5hMicro, now.Add(-5 * time.Hour)},
		{&limits.Window1dMicro, now.Add(-24 * time.Hour)},
		{&limits.Window7dMicro, now.Add(-7 * 24 * time.Hour)},
		{&limits.QuotaMicro, time.Time{}},
	} {
		*tc.field = int64Ptr(100)
		if from, check := limits.admissionUsageFrom(now); !check || !from.Equal(tc.want) {
			t.Fatalf("from=%v check=%v, want %v", from, check, tc.want)
		}
	}
}

// testAPIKeyLimits 夹住个人密钥的额度、滑动窗口与限制编辑；内存与 Postgres 必须同语义。
func testAPIKeyLimits(t *testing.T, ctx context.Context, s PlatformStore) {
	owner := mustUser(t, ctx, s, "key-limits-owner@store.test")
	other := mustUser(t, ctx, s, "key-limits-other@store.test")
	wallet, err := s.EnsurePersonalAccount(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsurePersonalAccount(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	quota := "100.00000000"
	if _, err := s.UpdateTeam(ctx, wallet.ID, UpdateTeamPatch{QuotaCredits: &quota}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	newKey := func(limits APIKeyLimits) APIKeyRecord {
		t.Helper()
		id := uuid.NewString()
		return APIKeyRecord{ID: id, UserID: owner.ID, BillingAccountID: wallet.ID, Name: "limits",
			TokenHash: crypto.HashToken(id), TokenHint: "limit", CreatedAt: now.Add(-time.Hour), APIKeyLimits: limits}
	}
	admit := func(key APIKeyRecord, requestID string) (string, ReserveResult) {
		t.Helper()
		reservationID := uuid.NewString()
		got, err := s.AdmitUsage(ctx, ReserveQuotaInput{ID: reservationID, UserID: owner.ID, TeamID: wallet.ID,
			RequestID: requestID, CreatedAt: now, APIKeyID: key.ID})
		if err != nil {
			t.Fatalf("admission error: %v", err)
		}
		return reservationID, got
	}
	settle := func(key APIKeyRecord, reservationID, requestID string, micro int64, at time.Time) {
		t.Helper()
		record := UsageRecord{ID: uuid.NewString(), UserID: owner.ID, TeamID: wallet.ID, Model: "m", UpstreamModel: "m",
			RequestID: requestID, CreditsMicro: micro, Status: UsageStatusOk, CreatedAt: at, APIKeyID: key.ID}
		if err := s.SettleReservation(ctx, reservationID, record); err != nil {
			t.Fatalf("settle: %v", err)
		}
	}

	// 非法限制在创建时即被拒绝，不落库。
	for _, bad := range []APIKeyLimits{
		{QuotaMicro: int64Ptr(0)},
		{Window5hMicro: int64Ptr(-1)},
		{ConcurrencyLimit: 1001},
		{IPAllowlist: []string{" "}},
		{AllowedModels: make([]string, maxAPIKeyListEntries+1)},
	} {
		if err := s.CreateAPIKey(ctx, newKey(bad)); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid limits %+v accepted: %v", bad, err)
		}
	}

	// 总额度：已结算用量达到上限后拒绝新请求，其余密钥不受影响。
	capped := newKey(APIKeyLimits{QuotaMicro: int64Ptr(100_000)})
	free := newKey(APIKeyLimits{})
	for _, key := range []APIKeyRecord{capped, free} {
		if err := s.CreateAPIKey(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	id, got := admit(capped, "quota-1")
	if got != ReserveReserved {
		t.Fatalf("first admission = %v", got)
	}
	// 准入不占额度：未结算前同一密钥可继续被受理。
	unsettledID, got := admit(capped, "quota-2")
	if got != ReserveReserved {
		t.Fatalf("unsettled admission = %v", got)
	}
	// 用例结束前释放未结算身份，避免污染后续套件对“无遗留预留”的断言。
	if err := s.ReleaseReservationByID(ctx, unsettledID, now); err != nil {
		t.Fatal(err)
	}
	settle(capped, id, "quota-1", 100_000, now)
	if _, got = admit(capped, "quota-3"); got != ReserveDeniedKeyQuota {
		t.Fatalf("over quota admission = %v", got)
	}
	freeID, got := admit(free, "quota-free")
	if got != ReserveReserved {
		t.Fatalf("unlimited key admission = %v", got)
	}
	if err := s.ReleaseReservationByID(ctx, freeID, now); err != nil {
		t.Fatal(err)
	}

	// 滑动窗口：窗口外的历史用量不计入，窗口内达到上限才拒绝。
	windowed := newKey(APIKeyLimits{Window5hMicro: int64Ptr(50_000)})
	if err := s.CreateAPIKey(ctx, windowed); err != nil {
		t.Fatal(err)
	}
	id, got = admit(windowed, "win-old")
	if got != ReserveReserved {
		t.Fatalf("window admission = %v", got)
	}
	settle(windowed, id, "win-old", 90_000, time.Now().Add(-6*time.Hour))
	id, got = admit(windowed, "win-new")
	if got != ReserveReserved {
		t.Fatalf("usage outside the window must not count: %v", got)
	}
	settle(windowed, id, "win-new", 50_000, time.Now().Add(-time.Hour))
	if _, got = admit(windowed, "win-blocked"); got != ReserveDeniedKeyWindow {
		t.Fatalf("usage inside the window must block: %v", got)
	}
	totals, err := s.SumAPIKeyUsage(ctx, windowed.ID, time.Now())
	if err != nil || totals.TotalMicro != 140000 || totals.Window5hMicro != 50000 || totals.Window1dMicro != 140000 || totals.Window7dMicro != 140000 {
		t.Fatalf("usage totals = %+v, %v", totals, err)
	}

	// 限制可以在请求间修改。最长窗口和累计额度都必须包含更短窗口以外的记录。
	mixed := newKey(APIKeyLimits{})
	if err := s.CreateAPIKey(ctx, mixed); err != nil {
		t.Fatal(err)
	}
	for _, age := range []time.Duration{6 * time.Hour, 2 * 24 * time.Hour, 8 * 24 * time.Hour} {
		req := uuid.NewString()
		id, got := admit(mixed, req)
		if got != ReserveReserved {
			t.Fatalf("unlimited admission = %v", got)
		}
		settle(mixed, id, req, 10_000, now.Add(-age))
	}
	for _, tc := range []struct {
		limits APIKeyLimits
		want   ReserveResult
	}{
		{APIKeyLimits{Window5hMicro: int64Ptr(1), Window1dMicro: int64Ptr(10_000)}, ReserveDeniedKeyWindow},
		{APIKeyLimits{Window1dMicro: int64Ptr(15_000), Window7dMicro: int64Ptr(20_000)}, ReserveDeniedKeyWindow},
		{APIKeyLimits{Window7dMicro: int64Ptr(25_000), QuotaMicro: int64Ptr(30_000)}, ReserveDeniedKeyQuota},
	} {
		if ok, err := s.UpdateAPIKeyLimits(ctx, owner.ID, mixed.ID, tc.limits); !ok || err != nil {
			t.Fatal("update mixed limits", err)
		}
		if _, got := admit(mixed, uuid.NewString()); got != tc.want {
			t.Fatalf("mixed admission = %v, want %v", got, tc.want)
		}
	}

	// 编辑限制：只有持有人能改，已吊销的密钥不可改，非法值被拒绝，结果可读回。
	limits := APIKeyLimits{
		QuotaMicro: int64Ptr(500_000_000), ConcurrencyLimit: 3,
		IPAllowlist: []string{"203.0.113.0/24"}, IPBlocklist: []string{"198.51.100.7"}, AllowedModels: []string{"chat-model"},
	}
	if found, err := s.UpdateAPIKeyLimits(ctx, other.ID, free.ID, limits); found || err != nil {
		t.Fatalf("another user updated the key: %v %v", found, err)
	}
	if found, err := s.UpdateAPIKeyLimits(ctx, owner.ID, free.ID, APIKeyLimits{ConcurrencyLimit: -1}); found || !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid update = %v %v", found, err)
	}
	if found, err := s.UpdateAPIKeyLimits(ctx, owner.ID, free.ID, limits); !found || err != nil {
		t.Fatalf("owner update: %v %v", found, err)
	}
	read, err := s.FindAPIKeyByHash(ctx, free.TokenHash)
	if err != nil || read == nil || read.QuotaMicro == nil || *read.QuotaMicro != 500_000_000 || read.ConcurrencyLimit != 3 ||
		len(read.IPAllowlist) != 1 || read.IPAllowlist[0] != "203.0.113.0/24" ||
		len(read.IPBlocklist) != 1 || len(read.AllowedModels) != 1 || read.AllowedModels[0] != "chat-model" {
		t.Fatalf("limits did not round trip: %+v %v", read, err)
	}
	// 读到的切片是副本：改动返回值不能影响存储（内存实现的别名陷阱）。
	read.AllowedModels[0] = "tampered"
	*read.QuotaMicro = 1
	again, err := s.FindAPIKeyByHash(ctx, free.TokenHash)
	if err != nil || again.AllowedModels[0] != "chat-model" || *again.QuotaMicro != 500_000_000 {
		t.Fatalf("stored limits aliased the returned record: %+v %v", again, err)
	}
	// 清除限制：零值覆盖全部字段。
	if found, err := s.UpdateAPIKeyLimits(ctx, owner.ID, free.ID, APIKeyLimits{}); !found || err != nil {
		t.Fatalf("clear limits: %v %v", found, err)
	}
	if cleared, _ := s.FindAPIKeyByHash(ctx, free.TokenHash); cleared == nil || cleared.QuotaMicro != nil ||
		cleared.ConcurrencyLimit != 0 || len(cleared.IPAllowlist) != 0 || len(cleared.AllowedModels) != 0 {
		t.Fatalf("limits were not cleared: %+v", cleared)
	}
	if found, err := s.RevokeAPIKey(ctx, owner.ID, free.ID, now); !found || err != nil {
		t.Fatal(err)
	}
	if found, err := s.UpdateAPIKeyLimits(ctx, owner.ID, free.ID, limits); found || err != nil {
		t.Fatalf("revoked key was editable: %v %v", found, err)
	}
}
