package apiapp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/alipay"
	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func applyPaymentTrade(ctx context.Context, deps *Deps, order *store.PaymentOrderRecord, trade alipay.Trade, payload []byte) (*store.PaymentOrderRecord, error) {
	if trade.OutTradeNo != order.OutTradeNo || trade.AppID != order.AppID || trade.SellerID != order.SellerID || trade.AmountFen != order.AmountFen {
		return nil, store.ErrPaymentConflict
	}
	switch trade.Status {
	case "TRADE_SUCCESS", "TRADE_FINISHED":
		paidAt := trade.PaidAt
		// 支付状态和金额已经验签；部分历史订单查单不带付款时间，记录确认时间而不丢弃支付事实。
		if paidAt.IsZero() {
			paidAt = deps.Now()
		}
		saved, duplicate, err := deps.Store.ClaimPaymentSuccess(ctx, store.PaymentSuccessInput{OutTradeNo: order.OutTradeNo, TargetType: order.TargetType, TargetID: order.TargetID, TeamID: order.TeamID, AppID: trade.AppID, SellerID: trade.SellerID, AmountFen: trade.AmountFen, TradeNo: trade.TradeNo, PaidAt: paidAt, NotifyPayload: payload})
		if err == nil && !duplicate && deps.ConfigEvents != nil {
			deps.ConfigEvents.Emit(events.DomainTeams)
		}
		return saved, err
	case "TRADE_CLOSED":
		return deps.Store.ClosePaymentOrder(ctx, order.OutTradeNo, deps.Now())
	case "WAIT_BUYER_PAY":
		return order, nil
	default:
		return nil, store.ErrPaymentConflict
	}
}

const (
	paymentNotFoundGrace  = 5 * time.Minute
	paymentRetryMinimum   = 5 * time.Minute
	paymentReconcileLease = 2 * time.Minute
)

var (
	errPaymentReconcileConfig = errors.New("payment reconcile configuration unavailable")
	errPaymentQuery           = errors.New("payment query")
	errPaymentClose           = errors.New("payment close")
)

// 分类仅使用固定值。底层网络或支付错误可能包含请求信息，不写入日志。
func paymentReconcileReason(err error) string {
	switch {
	case errors.Is(err, errPaymentReconcileConfig):
		return "configuration"
	case errors.Is(err, alipay.ErrInvalidSignature):
		return "signature"
	case errors.Is(err, store.ErrPaymentConflict):
		return "order_mismatch"
	case errors.Is(err, alipay.ErrTradeNotExist):
		return "trade_not_found"
	case errors.Is(err, alipay.ErrBusinessFailure):
		return "provider_rejected"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "unavailable"
	}
}

func reconcilePaymentOrder(ctx context.Context, deps *Deps, order *store.PaymentOrderRecord) (*store.PaymentOrderRecord, error) {
	if order.Status == store.PaymentPaid {
		return order, nil
	}
	client, err := paymentClientForOrder(ctx, deps, order)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPaymentReconcileConfig, err)
	}
	queryCtx, cancel := context.WithTimeout(ctx, paymentQueryTimeout)
	trade, err := client.Query(queryCtx, order.OutTradeNo)
	cancel()
	if errors.Is(err, alipay.ErrTradeNotExist) {
		// 本地到期本身不能证明未付款；支付宝验签确认无此交易且超过绝对截止后才关闭。
		now := deps.Now()
		if order.Status == store.PaymentPending && !now.Before(order.ExpiresAt.Add(paymentNotFoundGrace)) {
			return deps.Store.ClosePaymentOrder(ctx, order.OutTradeNo, now)
		}
		return order, nil
	}
	if err != nil {
		code, subCode := alipay.BusinessFailureCodes(err)
		// 只有验签后的查单系统错误允许尝试关单。其他失败无法证明当前交易允许关单。
		if code == "40004" && subCode == "ACQ.SYSTEM_ERROR" && order.Status == store.PaymentPending && !deps.Now().Before(order.ExpiresAt) {
			return closeExpiredPaymentOrder(ctx, client, deps, order, "")
		}
		return nil, fmt.Errorf("%w: %w", errPaymentQuery, err)
	}
	saved, err := applyPaymentTrade(ctx, deps, order, *trade, []byte(`{"source":"query"}`))
	if err != nil {
		return nil, err
	}
	if trade.Status == "WAIT_BUYER_PAY" && order.Status == store.PaymentPending && !deps.Now().Before(order.ExpiresAt) {
		return closeExpiredPaymentOrder(ctx, client, deps, order, trade.TradeNo)
	}
	return saved, nil
}

func closeExpiredPaymentOrder(ctx context.Context, client *alipay.Client, deps *Deps, order *store.PaymentOrderRecord, expectedTradeNo string) (*store.PaymentOrderRecord, error) {
	closeCtx, cancelClose := context.WithTimeout(ctx, paymentQueryTimeout)
	defer cancelClose()
	closed, err := client.Close(closeCtx, order.OutTradeNo)
	if err != nil {
		// 关单找不到交易可能与查单结果矛盾，交给下一次查单确认。
		return nil, fmt.Errorf("%w: %w", errPaymentClose, err)
	}
	if closed.OutTradeNo != order.OutTradeNo || closed.AppID != order.AppID || closed.SellerID != order.SellerID || closed.Status != "TRADE_CLOSED" || (expectedTradeNo != "" && closed.TradeNo != expectedTradeNo) {
		return nil, fmt.Errorf("%w: %w", errPaymentClose, store.ErrPaymentConflict)
	}
	return deps.Store.ClosePaymentOrder(ctx, order.OutTradeNo, deps.Now())
}

// 查询缺少交易记录时直接等到宽限期结束，避免在同一窗口里反复查单。
func nextPaymentReconciliation(expires, now time.Time, err error) time.Time {
	if err == nil {
		if now.Before(expires) {
			return expires
		}
		graceEnd := expires.Add(paymentNotFoundGrace)
		if now.Before(graceEnd) {
			return graceEnd
		}
		// 查单与写入下次时间之间刚好跨过宽限期，由下一轮处理。
		return now.Add(time.Minute)
	}
	if errors.Is(err, errPaymentClose) && errors.Is(err, alipay.ErrTradeNotExist) && now.Before(expires.Add(paymentNotFoundGrace)) {
		return expires.Add(paymentNotFoundGrace)
	}
	// 随过期时长拉长重试间隔，避免长期异常订单持续占用请求，但至少间隔五分钟且最多每小时核对一次。
	return now.Add(max(paymentRetryMinimum, min(time.Hour, now.Sub(expires)/2)))
}

func paymentReconcileStage(err error) string {
	switch {
	case errors.Is(err, errPaymentReconcileConfig):
		return "configuration"
	case errors.Is(err, errPaymentQuery):
		return "query"
	case errors.Is(err, errPaymentClose):
		return "close"
	default:
		return "apply"
	}
}

func reconcileDuePayments(ctx context.Context, deps *Deps) {
	// 每次只领取即将处理的一笔，避免前一笔慢请求耗尽同批其他订单的租期。
	for i := 0; i < 20 && ctx.Err() == nil; i++ {
		at := deps.Now()
		leaseUntil := at.Add(paymentReconcileLease)
		order, err := deps.Store.ClaimDuePaymentReconciliation(ctx, at, leaseUntil)
		if err != nil {
			if ctx.Err() == nil && deps.Logger != nil {
				deps.Logger.Warn("支付订单核对队列不可用")
			}
			return
		}
		if order == nil {
			return
		}
		// 查询和关单各自有超时；整个任务也必须在租约生效期间结束。
		workCtx, cancel := context.WithTimeout(ctx, 3*paymentQueryTimeout)
		saved, err := reconcilePaymentOrder(workCtx, deps, order)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil && saved.Status != store.PaymentPending {
			continue
		}
		now := deps.Now()
		next := nextPaymentReconciliation(order.ExpiresAt, now, err)
		if writeErr := deps.Store.FinishPaymentReconciliation(ctx, order.OutTradeNo, leaseUntil, next); writeErr != nil {
			if deps.Logger != nil {
				deps.Logger.Warn("支付订单重试时间写入失败", "outTradeNo", order.OutTradeNo)
			}
			return
		}
		if err != nil && deps.Logger != nil {
			fields := []any{"outTradeNo", order.OutTradeNo, "stage", paymentReconcileStage(err), "reason", paymentReconcileReason(err), "retryAt", next}
			code, subCode := alipay.BusinessFailureCodes(err)
			if code != "" {
				fields = append(fields, "code", code)
			}
			if subCode != "" {
				fields = append(fields, "subCode", subCode)
			}
			deps.Logger.Warn("支付订单等待再次核对", fields...)
		}
	}
}

func StartPaymentReconciler(ctx context.Context, deps *Deps, interval time.Duration) {
	if deps == nil || deps.Store == nil {
		return
	}
	if interval <= 0 {
		interval = time.Minute
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			reconcileDuePayments(ctx, deps)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
