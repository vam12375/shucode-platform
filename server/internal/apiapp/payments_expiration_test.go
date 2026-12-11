package apiapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/alipay"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func signedAlipayResponse(t *testing.T, key *rsa.PrivateKey, method string, response json.RawMessage) []byte {
	t.Helper()
	digest := sha256.Sum256(response)
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return []byte(fmt.Sprintf(`{"alipay_trade_%s_response":%s,"sign":%q}`, method, response, base64.StdEncoding.EncodeToString(signature)))
}

func createExpiredPaymentOrder(t *testing.T, f *apiFixture, configurationID string, expiresAt time.Time) *store.PaymentOrderRecord {
	t.Helper()
	ctx := context.Background()
	user, err := f.store.FindUserByEmail(ctx, "admin@mendao.chat")
	if err != nil || user == nil {
		t.Fatalf("load payment test user: user=%+v err=%v", user, err)
	}
	account, err := f.store.EnsurePersonalAccount(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	order, err := f.store.CreatePaymentOrder(ctx, store.PaymentOrderRecord{
		ID: uuid.NewString(), OutTradeNo: "expire-" + uuid.NewString(), Provider: store.PaymentProviderAlipay,
		ConfigurationID: configurationID, TargetType: store.PaymentTargetPersonal, TargetID: user.ID,
		TeamID: account.ID, UserID: user.ID, AppID: "2026000000000001", SellerID: "2088000000000001",
		AmountFen: 100, CreditMicro: 100 * store.MicroCreditsPerFen, Subject: "支付过期测试",
		CreatedAt: expiresAt.Add(-30 * time.Minute), ExpiresAt: expiresAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return order
}

func installPaymentResponses(f *apiFixture, key *rsa.PrivateKey, responses map[string]json.RawMessage, calls *[]string) {
	f.deps.PaymentHTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		method := strings.TrimPrefix(req.Form.Get("method"), "alipay.trade.")
		*calls = append(*calls, method)
		response, ok := responses[method]
		if !ok {
			return nil, fmt.Errorf("unexpected Alipay method %q", method)
		}
		body := signedAlipayResponse(f.t, key, method, response)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body))), Header: make(http.Header), Request: req}, nil
	})}
}

func TestExpiredUnpaidPaymentOrderUsesVerifiedClose(t *testing.T) {
	f := newAPIFixture(t)
	private, public, key := paymentKeys(t)
	configurePayments(t, f, private, public)
	now := time.Now().UTC().Truncate(time.Second)
	expiredAt := now.Add(-time.Minute)
	order := createExpiredPaymentOrder(t, f, mustPaymentConfigID(t, f), expiredAt)
	query := json.RawMessage(fmt.Sprintf(`{"code":"10000","out_trade_no":%q,"trade_no":"202612100001","app_id":"2026000000000001","seller_id":"2088000000000001","trade_status":"WAIT_BUYER_PAY","total_amount":"1.00"}`, order.OutTradeNo))
	close := json.RawMessage(fmt.Sprintf(`{"code":"10000","out_trade_no":%q,"trade_no":"202612100001","app_id":"2026000000000001","seller_id":"2088000000000001"}`, order.OutTradeNo))
	var calls []string
	installPaymentResponses(f, key, map[string]json.RawMessage{"query": query, "close": close}, &calls)
	f.deps.Now = func() time.Time { return now }

	saved, err := reconcilePaymentOrder(context.Background(), f.deps, order)
	if err != nil || saved == nil || saved.Status != store.PaymentClosed {
		t.Fatalf("expired unpaid order was not closed: %+v %v", saved, err)
	}
	if len(calls) != 2 || calls[0] != "query" || calls[1] != "close" {
		t.Fatalf("provider calls = %v, want query then close", calls)
	}
}

func TestExpiredPaymentQueryBusinessFailureCanCloseOnlyWithVerifiedClose(t *testing.T) {
	f := newAPIFixture(t)
	private, public, key := paymentKeys(t)
	configurePayments(t, f, private, public)
	now := time.Now().UTC().Truncate(time.Second)
	order := createExpiredPaymentOrder(t, f, mustPaymentConfigID(t, f), now.Add(-time.Minute))
	query := json.RawMessage(`{"code":"40004","sub_code":"ACQ.SYSTEM_ERROR"}`)
	close := json.RawMessage(fmt.Sprintf(`{"code":"10000","out_trade_no":%q,"trade_no":"202612100002","app_id":"2026000000000001","seller_id":"2088000000000001"}`, order.OutTradeNo))
	var calls []string
	installPaymentResponses(f, key, map[string]json.RawMessage{"query": query, "close": close}, &calls)
	f.deps.Now = func() time.Time { return now }

	saved, err := reconcilePaymentOrder(context.Background(), f.deps, order)
	if err != nil || saved == nil || saved.Status != store.PaymentClosed {
		t.Fatalf("verified provider close was not used after query failure: %+v %v", saved, err)
	}
	if len(calls) != 2 || calls[0] != "query" || calls[1] != "close" {
		t.Fatalf("provider calls = %v, want query then close", calls)
	}
}

func TestPaymentQueryFailureDoesNotTriggerClose(t *testing.T) {
	f := newAPIFixture(t)
	private, public, key := paymentKeys(t)
	_, _, otherKey := paymentKeys(t)
	configurePayments(t, f, private, public)
	configID := mustPaymentConfigID(t, f)
	now := time.Now().UTC().Truncate(time.Second)
	f.deps.Now = func() time.Time { return now }
	systemError := json.RawMessage(`{"code":"40004","sub_code":"ACQ.SYSTEM_ERROR"}`)
	for _, tc := range []struct {
		name      string
		response  json.RawMessage
		signer    *rsa.PrivateKey
		err       error
		unexpired bool
		closed    bool
	}{
		{name: "invalid signature", response: systemError, signer: otherKey, err: alipay.ErrInvalidSignature},
		{name: "wrong order", response: json.RawMessage(`{"code":"40004","sub_code":"ACQ.SYSTEM_ERROR","out_trade_no":"other-order"}`), signer: key, err: alipay.ErrInvalidSignature},
		{name: "unlisted business error", response: json.RawMessage(`{"code":"40004","sub_code":"ACQ.ACCESS_FORBIDDEN"}`), signer: key, err: alipay.ErrBusinessFailure},
		{name: "transport error"},
		{name: "unexpired", response: systemError, signer: key, err: alipay.ErrBusinessFailure, unexpired: true},
		{name: "already closed", response: systemError, signer: key, err: alipay.ErrBusinessFailure, closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			expiresAt := now.Add(-time.Minute)
			if tc.unexpired {
				expiresAt = now.Add(time.Minute)
			}
			order := createExpiredPaymentOrder(t, f, configID, expiresAt)
			if tc.closed {
				var err error
				order, err = f.store.ClosePaymentOrder(ctx, order.OutTradeNo, now)
				if err != nil {
					t.Fatal(err)
				}
			}
			responses := map[string]json.RawMessage{}
			if tc.response != nil {
				responses["query"] = tc.response
			}
			var calls []string
			installPaymentResponses(f, tc.signer, responses, &calls)

			_, err := reconcilePaymentOrder(ctx, f.deps, order)
			if !errors.Is(err, errPaymentQuery) || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Fatalf("unexpected query error: %v", err)
			}
			if len(calls) != 1 || calls[0] != "query" {
				t.Fatalf("provider calls = %v, want only query", calls)
			}
			saved, err := f.store.GetPaymentOrder(ctx, order.OutTradeNo)
			if err != nil || saved == nil || saved.Status != order.Status {
				t.Fatalf("query failure changed order status: %+v %v", saved, err)
			}
		})
	}
}

func TestPaymentReconcileRequiresMatchingHistoricalConfiguration(t *testing.T) {
	f := newAPIFixture(t)
	private, public, key := paymentKeys(t)
	configurePayments(t, f, private, public)
	configID := mustPaymentConfigID(t, f)
	now := time.Now().UTC().Truncate(time.Second)
	f.deps.Now = func() time.Time { return now }
	order := createExpiredPaymentOrder(t, f, configID, now.Add(-time.Hour))
	ctx := context.Background()
	config, err := loadPaymentConfig(ctx, f.deps, configID)
	if err != nil {
		t.Fatal(err)
	}
	config.SellerID = "2088000000000002"
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetConfigValue(ctx, paymentConfigVersionPrefix+configID, raw); err != nil {
		t.Fatal(err)
	}
	var calls []string
	query := json.RawMessage(`{"code":"40004","sub_code":"ACQ.TRADE_NOT_EXIST"}`)
	installPaymentResponses(f, key, map[string]json.RawMessage{"query": query}, &calls)

	_, err = reconcilePaymentOrder(ctx, f.deps, order)
	if !errors.Is(err, errPaymentReconcileConfig) || !errors.Is(err, store.ErrPaymentConflict) || len(calls) != 0 {
		t.Fatalf("configuration mismatch reached provider: calls=%v err=%v", calls, err)
	}
	saved, err := f.store.GetPaymentOrder(ctx, order.OutTradeNo)
	if err != nil || saved == nil || saved.Status != store.PaymentPending {
		t.Fatalf("configuration mismatch changed order status: %+v %v", saved, err)
	}
}

func TestTradeNotExistWaitsForGracePeriodThenCloses(t *testing.T) {
	f := newAPIFixture(t)
	private, public, key := paymentKeys(t)
	configurePayments(t, f, private, public)
	expiresAt := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	order := createExpiredPaymentOrder(t, f, mustPaymentConfigID(t, f), expiresAt)
	query := json.RawMessage(`{"code":"40004","sub_code":"ACQ.TRADE_NOT_EXIST"}`)
	var calls []string
	installPaymentResponses(f, key, map[string]json.RawMessage{"query": query}, &calls)

	f.deps.Now = func() time.Time { return expiresAt.Add(paymentNotFoundGrace - time.Second) }
	saved, err := reconcilePaymentOrder(context.Background(), f.deps, order)
	if err != nil || saved == nil || saved.Status != store.PaymentPending {
		t.Fatalf("missing trade closed before grace period: %+v %v", saved, err)
	}
	f.deps.Now = func() time.Time { return expiresAt.Add(paymentNotFoundGrace) }
	saved, err = reconcilePaymentOrder(context.Background(), f.deps, order)
	if err != nil || saved == nil || saved.Status != store.PaymentClosed {
		t.Fatalf("missing trade was not closed at grace boundary: %+v %v", saved, err)
	}
	if len(calls) != 2 || calls[0] != "query" || calls[1] != "query" {
		t.Fatalf("provider calls = %v, want two signed queries", calls)
	}
}

func mustPaymentConfigID(t *testing.T, f *apiFixture) string {
	t.Helper()
	config, err := loadPaymentConfig(context.Background(), f.deps, "")
	if err != nil || config.ID == "" {
		t.Fatalf("load payment config: id=%q err=%v", config.ID, err)
	}
	return config.ID
}

func TestNextPaymentReconciliationUsesExpiryAndGraceBoundaries(t *testing.T) {
	expiresAt := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	now := expiresAt.Add(-time.Minute)
	if got := nextPaymentReconciliation(expiresAt, now, nil); !got.Equal(expiresAt) {
		t.Fatalf("healthy pending order next runs at %v, want expiry %v", got, expiresAt)
	}
	now = expiresAt.Add(time.Minute)
	if got := nextPaymentReconciliation(expiresAt, now, nil); !got.Equal(expiresAt.Add(paymentNotFoundGrace)) {
		t.Fatalf("not-found grace retry scheduled at %v", got)
	}
	failure := fmt.Errorf("%w: %w", errPaymentClose, errors.New("test failure"))
	now = expiresAt.Add(time.Minute)
	if got := nextPaymentReconciliation(expiresAt, now, failure); !got.Equal(now.Add(paymentRetryMinimum)) {
		t.Fatalf("new expiry failure retry scheduled at %v", got)
	}
	now = expiresAt.Add(48 * time.Hour)
	if got := nextPaymentReconciliation(expiresAt, now, failure); !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("historical expiry failure retry scheduled at %v", got)
	}
}

func TestPaymentCloseNotFoundKeepsOrderPendingForAnotherQuery(t *testing.T) {
	f := newAPIFixture(t)
	private, public, key := paymentKeys(t)
	configurePayments(t, f, private, public)
	expiresAt := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	order := createExpiredPaymentOrder(t, f, mustPaymentConfigID(t, f), expiresAt)
	query := json.RawMessage(fmt.Sprintf(`{"code":"10000","out_trade_no":%q,"trade_no":"202612100003","app_id":"2026000000000001","seller_id":"2088000000000001","trade_status":"WAIT_BUYER_PAY","total_amount":"1.00"}`, order.OutTradeNo))
	close := json.RawMessage(`{"code":"40004","sub_code":"ACQ.TRADE_NOT_EXIST"}`)
	var calls []string
	installPaymentResponses(f, key, map[string]json.RawMessage{"query": query, "close": close}, &calls)
	for _, tc := range []struct {
		elapsed time.Duration
		retry   time.Duration
	}{
		{elapsed: time.Minute, retry: paymentNotFoundGrace},
		{elapsed: 10 * time.Minute, retry: 10*time.Minute + paymentRetryMinimum},
	} {
		now := expiresAt.Add(tc.elapsed)
		f.deps.Now = func() time.Time { return now }
		calls = nil
		ctx := context.Background()
		_, err := reconcilePaymentOrder(ctx, f.deps, order)
		if !errors.Is(err, errPaymentClose) || !errors.Is(err, alipay.ErrTradeNotExist) {
			t.Fatalf("close not-found response was lost: %v", err)
		}
		if len(calls) != 2 || calls[0] != "query" || calls[1] != "close" {
			t.Fatalf("provider calls = %v, want query then close", calls)
		}
		if got, want := nextPaymentReconciliation(expiresAt, now, err), expiresAt.Add(tc.retry); !got.Equal(want) {
			t.Fatalf("close not-found scheduled at %v, want %v", got, want)
		}
		saved, err := f.store.GetPaymentOrder(ctx, order.OutTradeNo)
		if err != nil || saved == nil || saved.Status != store.PaymentPending {
			t.Fatalf("close not-found changed order status: %+v %v", saved, err)
		}
	}
}
