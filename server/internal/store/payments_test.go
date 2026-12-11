package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testPaymentOrders(t *testing.T, ctx context.Context, s PlatformStore) {
	user := mustUser(t, ctx, s, "payments@store.test")
	team, err := s.CreateTeam(ctx, CreateTeamInput{Name: "payment-target", QuotaCredits: "10", Unlimited: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateTeam(ctx, CreateTeamInput{Name: "payment-other", QuotaCredits: "2"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	newOrder := func(fen int64) PaymentOrderRecord {
		return PaymentOrderRecord{ID: uuid.NewString(), OutTradeNo: "pay_" + uuid.NewString(), Provider: PaymentProviderAlipay, ConfigurationID: uuid.NewString(), TargetType: PaymentTargetTeam, TargetID: team.ID, TeamID: team.ID, UserID: user.ID, AppID: "2026000000000001", SellerID: "2088000000000001", AmountFen: fen, CreditMicro: fen * MicroCreditsPerFen, Subject: "余额充值", CreatedAt: now, ExpiresAt: now.Add(30 * time.Minute)}
	}
	success := func(r PaymentOrderRecord) PaymentSuccessInput {
		return PaymentSuccessInput{OutTradeNo: r.OutTradeNo, TargetType: r.TargetType, TargetID: r.TargetID, TeamID: r.TeamID, AppID: r.AppID, SellerID: r.SellerID, AmountFen: r.AmountFen, TradeNo: "trade_" + r.ID, PaidAt: now.Add(time.Minute), NotifyPayload: []byte(`{"status":"TRADE_SUCCESS"}`)}
	}
	record := newOrder(1)
	record.TestPayment = true
	saved, err := s.CreatePaymentOrder(ctx, record)
	if err != nil || saved == nil || saved.Status != PaymentPending {
		t.Fatalf("create: %+v %v", saved, err)
	}
	replay := record
	replay.ID = uuid.NewString()
	replay.CreatedAt = now.Add(time.Second)
	replay.ExpiresAt = replay.CreatedAt.Add(30 * time.Minute)
	repeated, err := s.CreatePaymentOrder(ctx, replay)
	if err != nil || repeated.ID != record.ID {
		t.Fatalf("idempotent create: %+v %v", repeated, err)
	}
	conflict := record
	conflict.AmountFen = 2
	conflict.CreditMicro = 2 * MicroCreditsPerFen
	if _, err = s.CreatePaymentOrder(ctx, conflict); !errors.Is(err, ErrPaymentConflict) {
		t.Fatalf("conflicting create: %v", err)
	}
	input := success(record)
	for label, bad := range map[string]PaymentSuccessInput{"amount": func() PaymentSuccessInput { v := input; v.AmountFen++; return v }(), "target": func() PaymentSuccessInput { v := input; v.TargetID = other.ID; return v }(), "team": func() PaymentSuccessInput { v := input; v.TeamID = other.ID; return v }(), "app": func() PaymentSuccessInput { v := input; v.AppID = "wrong"; return v }(), "seller": func() PaymentSuccessInput { v := input; v.SellerID = "wrong"; return v }()} {
		if _, _, err = s.ClaimPaymentSuccess(ctx, bad); !errors.Is(err, ErrPaymentConflict) {
			t.Errorf("%s mismatch: %v", label, err)
		}
	}
	var applied atomic.Int64
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			order, duplicate, err := s.ClaimPaymentSuccess(ctx, input)
			if err != nil || order == nil || order.Status != PaymentPaid {
				t.Errorf("concurrent payment: %+v %v", order, err)
				return
			}
			if !duplicate {
				applied.Add(1)
			}
		}()
	}
	wg.Wait()
	if applied.Load() != 1 {
		t.Fatalf("first applications: %d", applied.Load())
	}
	updated, _ := s.GetTeam(ctx, team.ID)
	flows, _ := s.ListQuotaAdjustments(ctx, team.ID, 100)
	audits, _ := s.ListAuditLogs(ctx, AuditLogFilter{TeamID: team.ID})
	if updated.QuotaCredits != "10.01000000" || updated.UsedCredits != "0.00000000" || !updated.Unlimited || len(flows) != 1 || flows[0].Action != "alipay_recharge" || len(audits) != 1 || audits[0].Action != "payment.recharge" {
		t.Fatalf("atomic 0.01 recharge: %+v %+v %+v", updated, flows, audits)
	}
	paid, _ := s.GetPaymentOrder(ctx, record.OutTradeNo)
	paid.NotifyPayload[0] = 'x'
	*paid.PaidAt = time.Time{}
	isolated, _ := s.GetPaymentOrder(ctx, record.OutTradeNo)
	if isolated.NotifyPayload[0] != '{' || isolated.PaidAt.IsZero() {
		t.Fatal("order return values alias storage")
	}
	if closed, err := s.ClosePaymentOrder(ctx, record.OutTradeNo, now.Add(2*time.Minute)); err != nil || closed.Status != PaymentPaid {
		t.Fatalf("close cannot reverse paid: %+v %v", closed, err)
	}
	badTrade := input
	badTrade.TradeNo = "other-trade"
	if _, _, err = s.ClaimPaymentSuccess(ctx, badTrade); !errors.Is(err, ErrPaymentConflict) {
		t.Fatalf("paid order different transaction: %v", err)
	}
	otherOrder := newOrder(100)
	if _, err = s.CreatePaymentOrder(ctx, otherOrder); err != nil {
		t.Fatal(err)
	}
	reused := success(otherOrder)
	reused.TradeNo = input.TradeNo
	if _, _, err = s.ClaimPaymentSuccess(ctx, reused); !errors.Is(err, ErrPaymentConflict) {
		t.Fatalf("transaction reused: %v", err)
	}
	unmodified, _ := s.GetPaymentOrder(ctx, otherOrder.OutTradeNo)
	updated, _ = s.GetTeam(ctx, team.ID)
	if unmodified.Status != PaymentPending || updated.QuotaCredits != "10.01000000" {
		t.Fatal("transaction conflict must roll back balance and order")
	}
	if _, err = s.ClosePaymentOrder(ctx, otherOrder.OutTradeNo, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if order, _, err := s.ClaimPaymentSuccess(ctx, success(otherOrder)); err != nil || order.Status != PaymentPaid {
		t.Fatalf("closed payment success should repair: %+v %v", order, err)
	}
	// 停用只阻止消费，不能丢弃已经支付的应收事实。
	disabled := now.Add(3 * time.Minute)
	if _, err = s.UpdateTeam(ctx, team.ID, UpdateTeamPatch{HasDisabled: true, DisabledAt: &disabled}); err != nil {
		t.Fatal(err)
	}
	personal := newOrder(200)
	personal.TargetType = PaymentTargetPersonal
	personal.TargetID = user.ID
	personalAccount, err := s.EnsurePersonalAccount(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	personal.TeamID = personalAccount.ID
	if _, err = s.CreatePaymentOrder(ctx, personal); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ClaimPaymentSuccess(ctx, success(personal)); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListPaymentOrders(ctx, PaymentOrderFilter{TargetType: PaymentTargetPersonal, TargetID: user.ID})
	if err != nil || len(list) != 1 || list[0].ID != personal.ID {
		t.Fatalf("personal target isolation: %+v %v", list, err)
	}
	list, err = s.ListPaymentOrders(ctx, PaymentOrderFilter{TeamID: team.ID, Limit: 1})
	if err != nil || len(list) != 1 {
		t.Fatalf("page 1: %+v %v", list, err)
	}
	next, err := s.ListPaymentOrders(ctx, PaymentOrderFilter{TeamID: team.ID, Limit: 1, BeforeCreatedAt: &list[0].CreatedAt, BeforeID: list[0].ID})
	if err != nil || len(next) != 1 || next[0].ID == list[0].ID {
		t.Fatalf("same timestamp cursor: %+v %v", next, err)
	}
	overflow := newOrder(1)
	if _, err = s.CreatePaymentOrder(ctx, overflow); err != nil {
		t.Fatal(err)
	}
	// numeric(18,8) 整数部分最多 10 位：再入账 0.01 credit 必然溢出。
	ceiling := "9999999999.99999900"
	if _, err = s.UpdateTeam(ctx, team.ID, UpdateTeamPatch{QuotaCredits: &ceiling}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ClaimPaymentSuccess(ctx, success(overflow)); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("overflow must fail: %v", err)
	}
	pending, _ := s.GetPaymentOrder(ctx, overflow.OutTradeNo)
	flows, _ = s.ListQuotaAdjustments(ctx, team.ID, 100)
	setQuotaRecorded := false
	for _, flow := range flows {
		if flow.Action == "set_quota" && flow.NewQuotaCredits == ceiling {
			setQuotaRecorded = true
		}
	}
	if pending.Status != PaymentPending || len(flows) != 3 || !setQuotaRecorded {
		t.Fatalf("overflow partially committed: status=%s flows=%+v", pending.Status, flows)
	}
	for label, invalid := range map[string]PaymentOrderRecord{"zero amount": func() PaymentOrderRecord { v := newOrder(0); return v }(), "mismatched credits": func() PaymentOrderRecord { v := newOrder(1); v.CreditMicro = 1; return v }(), "wrong team target": func() PaymentOrderRecord { v := newOrder(1); v.TargetID = other.ID; return v }(), "other personal target": func() PaymentOrderRecord { v := personal; v.UserID = uuid.NewString(); return v }()} {
		if _, err = s.CreatePaymentOrder(ctx, invalid); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("invalid %s: %v", label, err)
		}
	}
	missing := fmt.Sprintf("missing_%s", uuid.NewString())
	if order, err := s.GetPaymentOrder(ctx, missing); err != nil || order != nil {
		t.Fatalf("missing lookup: %+v %v", order, err)
	}
}

func testPaymentReconciliation(t *testing.T, ctx context.Context, s PlatformStore) {
	// 固定过去时间，覆盖迁移前没有 reconcile_after 的历史订单，隔离其它用例的数据。
	expires := time.Date(2020, 12, 10, 0, 30, 0, 123456000, time.UTC)
	user := mustUser(t, ctx, s, "payment-schedule@store.test")
	team, err := s.CreateTeam(ctx, CreateTeamInput{Name: "payment-schedule", QuotaCredits: "10"})
	if err != nil {
		t.Fatal(err)
	}
	create := func(id string, deadline time.Time) PaymentOrderRecord {
		t.Helper()
		order, err := s.CreatePaymentOrder(ctx, PaymentOrderRecord{
			ID: id, OutTradeNo: "pay_" + id, Provider: PaymentProviderAlipay, ConfigurationID: uuid.NewString(),
			TargetType: PaymentTargetTeam, TargetID: team.ID, TeamID: team.ID, UserID: user.ID,
			AppID: "2026000000000001", SellerID: "2088000000000001", AmountFen: 100, CreditMicro: 100 * MicroCreditsPerFen,
			Subject: "余额充值", CreatedAt: deadline.Add(-30 * time.Minute), ExpiresAt: deadline,
		})
		if err != nil {
			t.Fatal(err)
		}
		return *order
	}
	claim := func(at, until time.Time, want string) {
		t.Helper()
		rec, err := s.ClaimDuePaymentReconciliation(ctx, at, until)
		if err != nil || (rec == nil) != (want == "") || rec != nil && rec.ID != want {
			t.Fatalf("claim at %v: got %+v, want %q, error %v", at, rec, want, err)
		}
	}
	second := create("00000000-0000-4000-8000-000000000002", expires)
	first := create("00000000-0000-4000-8000-000000000001", expires)
	lease := expires.Add(time.Minute + 789*time.Nanosecond)
	claim(expires.Add(-time.Microsecond), lease, "")
	claim(expires, lease, first.ID)
	claim(expires, lease, second.ID)
	claim(expires, lease, "")

	retry := expires.Add(time.Hour)
	if err := s.FinishPaymentReconciliation(ctx, first.OutTradeNo, lease, retry); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListPaymentOrders(ctx, PaymentOrderFilter{TeamID: team.ID, Status: PaymentPending})
	if err != nil || len(rows) != 2 {
		t.Fatalf("leased or deferred orders missing from history: %+v %v", rows, err)
	}

	// 模拟领取后进程退出：同一份到期任务只交给一名接手者。
	nextLease := lease.Add(2 * time.Minute)
	var claims atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, err := s.ClaimDuePaymentReconciliation(ctx, lease, nextLease)
			if err != nil {
				t.Error(err)
			} else if rec != nil {
				if rec.ID != second.ID {
					t.Errorf("unexpected reclaimed order: %s", rec.ID)
				}
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatalf("expected one lease, got %d", claims.Load())
	}
	// 原进程晚到的完成动作不能覆盖接手者的租约，更不能把任务提前交回队列。
	if err := s.FinishPaymentReconciliation(ctx, second.OutTradeNo, lease, expires); err != nil {
		t.Fatal(err)
	}
	claim(lease, nextLease, "")

	if _, err := s.ClosePaymentOrder(ctx, second.OutTradeNo, lease); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishPaymentReconciliation(ctx, second.OutTradeNo, nextLease, retry); err != nil {
		t.Fatal(err)
	}
	claim(retry.Add(-time.Microsecond), retry, "")
	claim(retry, retry.Add(time.Minute), first.ID)
	if _, _, err := s.ClaimPaymentSuccess(ctx, PaymentSuccessInput{
		OutTradeNo: first.OutTradeNo, TargetType: first.TargetType, TargetID: first.TargetID,
		TeamID: team.ID, AppID: first.AppID, SellerID: first.SellerID, AmountFen: first.AmountFen,
		TradeNo: "txn_" + first.ID, PaidAt: expires.Add(-time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishPaymentReconciliation(ctx, first.OutTradeNo, retry.Add(time.Minute), retry); err != nil {
		t.Fatal(err)
	}
	claim(retry.Add(time.Hour), retry.Add(2*time.Hour), "")
}
