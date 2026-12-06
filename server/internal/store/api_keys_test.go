package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vam12375/shucode-platform/server/internal/crypto"
)

func testAPIKeys(t *testing.T, ctx context.Context, s PlatformStore) {
	owner := mustUser(t, ctx, s, "key-owner@store.test")
	other := mustUser(t, ctx, s, "key-other@store.test")
	wallet, err := s.EnsurePersonalAccount(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherWallet, err := s.EnsurePersonalAccount(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	quota := "1.00000000"
	if _, err := s.UpdateTeam(ctx, wallet.ID, UpdateTeamPatch{QuotaCredits: &quota}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	newKey := func(accountID string, expiresAt *time.Time) APIKeyRecord {
		t.Helper()
		id := uuid.NewString()
		return APIKeyRecord{ID: id, UserID: owner.ID, BillingAccountID: accountID,
			Name: "integration", TokenHash: crypto.HashToken(id), TokenHint: "test",
			CreatedAt: now.Add(-time.Hour), ExpiresAt: expiresAt}
	}
	if err := s.CreateAPIKey(ctx, newKey(otherWallet.ID, nil)); !errors.Is(err, ErrPersonalAccountForbidden) {
		t.Fatalf("another user's wallet: %v", err)
	}
	future, past := now.Add(time.Hour), now.Add(-time.Minute)
	first, second, expired := newKey(wallet.ID, &future), newKey(wallet.ID, nil), newKey(wallet.ID, &past)
	for _, key := range []APIKeyRecord{first, second, expired} {
		if err := s.CreateAPIKey(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	fromHash, err := s.FindAPIKeyByHash(ctx, first.TokenHash)
	if err != nil || fromHash == nil || fromHash.ID != first.ID || !fromHash.ActiveAt(now) {
		t.Fatalf("hash lookup failed: %v", err)
	}
	*fromHash.ExpiresAt = past
	fromOwner, err := s.FindAPIKeyForUser(ctx, owner.ID, first.ID)
	if err != nil || fromOwner == nil || fromOwner.TokenHash != "" || !fromOwner.ActiveAt(now) {
		t.Fatalf("owner metadata failed: %v", err)
	}
	if key, err := s.FindAPIKeyForUser(ctx, other.ID, first.ID); key != nil || err != nil {
		t.Fatalf("lookup leaked another user's key: %v", err)
	}
	if keys, err := s.ListAPIKeys(ctx, other.ID); len(keys) != 0 || err != nil {
		t.Fatalf("list leaked another user's key: %v", err)
	}
	if found, err := s.RevokeAPIKey(ctx, other.ID, first.ID, now); found || err != nil {
		t.Fatalf("another user could revoke the key: %v %v", found, err)
	}

	firstAccount := ReserveQuotaInput{ID: uuid.NewString(), UserID: owner.ID, TeamID: wallet.ID,
		RequestID: "same-request-id", CreatedAt: now, APIKeyID: first.ID}
	expectAdmission := func(input ReserveQuotaInput, want ReserveResult) {
		t.Helper()
		got, err := s.AdmitUsage(ctx, input)
		if err != nil || got != want {
			t.Fatalf("admission = %v, %v; want %v", got, err, want)
		}
	}
	wrongWallet := firstAccount
	wrongWallet.TeamID = otherWallet.ID
	expectAdmission(wrongWallet, ReserveDeniedAPIKey)
	withDevice := firstAccount
	withDevice.DeviceTokenID = uuid.NewString()
	expectAdmission(withDevice, ReserveDeniedAPIKey)
	secondAccount := firstAccount
	secondAccount.ID = uuid.NewString()
	secondAccount.APIKeyID = second.ID
	expiredAccount := firstAccount
	expiredAccount.ID = uuid.NewString()
	expiredAccount.APIKeyID = expired.ID
	legacy := firstAccount
	legacy.ID = uuid.NewString()
	legacy.APIKeyID = ""
	expectAdmission(expiredAccount, ReserveDeniedAPIKey)
	expectAdmission(firstAccount, ReserveReserved)
	expectAdmission(secondAccount, ReserveReserved)
	expectAdmission(legacy, ReserveReserved)
	if err := s.ReleaseReservationByID(ctx, legacy.ID, now); err != nil {
		t.Fatal(err)
	}
	duplicate := firstAccount
	duplicate.ID = uuid.NewString()
	expectAdmission(duplicate, ReserveDuplicate)

	rehashed := "upgraded-hash"
	if _, err := s.UpdateUser(ctx, owner.ID, UpdateUserPatch{PasswordHash: &rehashed}); err != nil {
		t.Fatal(err)
	}
	expectAdmission(duplicate, ReserveDuplicate)
	if found, err := s.RevokeAPIKey(ctx, owner.ID, first.ID, now); !found || err != nil {
		t.Fatalf("owner revoke: %v %v", found, err)
	}
	if found, err := s.RevokeAPIKey(ctx, owner.ID, first.ID, future); !found || err != nil {
		t.Fatalf("idempotent revoke: %v %v", found, err)
	}
	expectAdmission(duplicate, ReserveDeniedAPIKey)
	snapshot, err := s.GetQuotaReservation(ctx, firstAccount.ID)
	if err != nil || snapshot == nil || snapshot.APIKeyID != first.ID || snapshot.ReservedMicro != 0 {
		t.Fatalf("reservation snapshot = %+v, %v", snapshot, err)
	}
	record := UsageRecord{ID: uuid.NewString(), UserID: owner.ID, TeamID: wallet.ID, Model: "model", UpstreamModel: "model",
		RequestID: firstAccount.RequestID, CreditsMicro: 123_456_700, Status: UsageStatusOk, CreatedAt: now}
	wrong := record
	wrong.APIKeyID = second.ID
	if err := s.SettleReservation(ctx, firstAccount.ID, wrong); !errors.Is(err, ErrReservationMismatch) {
		t.Fatalf("forged attribution: %v", err)
	}
	for range 2 {
		if err := s.SettleReservation(ctx, firstAccount.ID, record); err != nil {
			t.Fatalf("settlement after revocation: %v", err)
		}
	}
	wallet, err = s.GetPersonalAccount(ctx, owner.ID)
	if err != nil || wallet == nil || wallet.UsedCredits != "1.23456700" || wallet.ReservedCredits != "0.00000000" {
		t.Fatalf("personal ledger settlement = %+v, %v", wallet, err)
	}
	filter := UsageFilter{TeamID: wallet.ID, UserID: owner.ID, APIKeyID: first.ID}
	rows, err := s.ListUsage(ctx, filter)
	if err != nil || len(rows) != 1 || rows[0].APIKeyID != first.ID {
		t.Fatalf("filtered settled usage = %+v, %v", rows, err)
	}
	filter.UserID = other.ID
	if rows, err = s.ListUsage(ctx, filter); len(rows) != 0 || err != nil {
		t.Fatalf("filter crossed ownership: %v", err)
	}
	keys, err := s.ListAPIKeys(ctx, owner.ID)
	if len(keys) != 3 || err != nil {
		t.Fatalf("owner key list length = %v, %v", len(keys), err)
	}
	for _, key := range keys {
		if key.TokenHash != "" {
			t.Fatal("owner list returned a hash")
		}
		if key.ID == first.ID {
			if key.Requests != 1 || key.CreditsMicro != 123_456_700 || key.LastUsedAt == nil ||
				key.RevokedAt == nil || !key.RevokedAt.Equal(now) {
				t.Fatal("first key metadata or totals disagree with persisted usage")
			}
		} else if key.Requests != 0 || key.CreditsMicro != 0 {
			t.Fatal("pending or unrelated usage counted toward another key")
		}
	}
	reset := "changed-password-hash"
	if _, err := s.UpdateUser(ctx, owner.ID, UpdateUserPatch{PasswordHash: &reset, RevokeAPIKeys: true}); err != nil {
		t.Fatal(err)
	}
	expectAdmission(secondAccount, ReserveDeniedAPIKey)
	compensated := record
	compensated.ID = uuid.NewString()
	compensated.CreditsMicro = 1700
	if err := s.EnqueuePendingSettlement(ctx, secondAccount.ID, compensated); err != nil {
		t.Fatal(err)
	}
	pending, err := s.ListPendingSettlements(ctx, PendingSettlementFilter{Status: PendingSettlementPending})
	if err != nil || len(pending) != 1 || pending[0].Record.APIKeyID != second.ID {
		t.Fatalf("pending settlement lost attribution: %d rows, %v", len(pending), err)
	}
	if err := s.ApplyPendingSettlement(ctx, pending[0]); err != nil {
		t.Fatal(err)
	}
	filter.UserID = owner.ID
	filter.APIKeyID = second.ID
	rows, err = s.ListUsage(ctx, filter)
	if err != nil || len(rows) != 1 || rows[0].APIKeyID != second.ID || rows[0].CreditsMicro != 1700 {
		t.Fatalf("compensated usage = %+v, %v", rows, err)
	}
	beforeDisable := newKey(wallet.ID, nil)
	if err := s.CreateAPIKey(ctx, beforeDisable); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateUser(ctx, owner.ID, UpdateUserPatch{HasDisabled: true, DisabledAt: &now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateUser(ctx, owner.ID, UpdateUserPatch{HasDisabled: true}); err != nil {
		t.Fatal(err)
	}
	afterEnable := firstAccount
	afterEnable.APIKeyID = beforeDisable.ID
	expectAdmission(afterEnable, ReserveDeniedAPIKey)
}
