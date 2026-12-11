import { useCallback, useEffect, useMemo, useRef, useState, lazy, Suspense } from "react";
import { ExternalLink, HandCoins, RefreshCw } from "lucide-react";
import { formatCreditsDisplay } from "@shucode-platform/contracts/credits";
import { api, type ApiError } from "../api.js";
import { useAuth } from "../auth.js";
import { toastOk } from "../components/Feedback.js";
import { Glyph, PageTitle } from "../components/Icon.js";
import { Select } from "../components/Select.js";
import { Chip, Notice } from "../components/StatusChip.js";
import { alipayURL, paymentAmount, paymentPhase, paymentStatusText, rechargeTeams, restorePaymentAttempt, sameAttempt, type PaymentAttempt, type PaymentStatus, type SavedPaymentAttempt } from "../payments.js";
import { formatShanghaiTime } from "../time.js";

const PaymentConfigPanel = lazy(() => import("./PaymentConfig.js"));

type AccountMode = "personal" | "team";
type TargetType = AccountMode;
interface AccountData {
  mode: AccountMode;
  personal: { id: string; name: string; quotaCredits: string; usedCredits: string; balanceCredits: string } | null;
  team?: { id: string; name: string; quotaCredits: string; usedCredits: string; balanceCredits: string };
  enabled: boolean;
}
interface PaymentOrder {
  id: string;
  outTradeNo: string;
  targetType: TargetType;
  targetId: string;
  teamId?: string;
  userId: string;
  amountYuan: string;
  creditAmount: string;
  status: PaymentStatus;
  testPayment: boolean;
  tradeNo?: string;
  createdAt: string;
  expiresAt: string;
  paidAt: string | null;
}

function mergeOrder(old: PaymentOrder | null | undefined, next: PaymentOrder): PaymentOrder {
  // 轮询、手动核对与列表读取可能乱序返回。关闭后仍可确认到账，较早的待付款响应不能覆盖终态。
  if (old?.outTradeNo === next.outTradeNo && (old.status === "paid" || (old.status === "closed" && next.status === "pending"))) return old;
  return next;
}

function OrderRow({ order, now, onReconcile, disabled }: { order: PaymentOrder; now: number; onReconcile: (order: PaymentOrder) => void; disabled: boolean }) {
  const status = paymentStatusText[paymentPhase(order, now)];
  return (
    <tr>
      <td className="readout payments-order-id">{order.outTradeNo}{order.testPayment ? <div><Chip tone="info">0.01 元测试</Chip></div> : null}</td>
      <td className="num">{order.amountYuan} 元</td>
      <td className="num">+{formatCreditsDisplay(order.creditAmount)} credit</td>
      <td>{order.targetType === "personal" ? "个人账户" : "团队共享"}</td>
      <td><Chip tone={status.tone}>{status.label}</Chip></td>
      <td className="readout">{formatShanghaiTime(order.createdAt)}</td>
      <td>
        {order.status !== "paid" ? (
          <button className="btn btn-ghost btn-sm" type="button" disabled={disabled} onClick={() => onReconcile(order)}>
            <Glyph icon={RefreshCw} size={13} /> 查询
          </button>
        ) : order.tradeNo ? <span className="readout">{order.tradeNo}</span> : "—"}
      </td>
    </tr>
  );
}

function sessionRead(key: string): string | null {
  try { return sessionStorage.getItem(key); } catch { return null; }
}
function sessionWrite(key: string, value: string | null): void {
  try { if (value === null) sessionStorage.removeItem(key); else sessionStorage.setItem(key, value); } catch { /* 受限浏览器仍可从服务端订单列表恢复。 */ }
}

export function PaymentsPage() {
  const { user, teams, team, memberships, canManagePlatform, refreshSession } = useAuth();
  const manageableTeams = useMemo(() => rechargeTeams(teams, memberships, canManagePlatform), [canManagePlatform, memberships, teams]);
  const attemptKey = "mendao:payments:v1:" + user.id + ":attempt";
  const orderKey = "mendao:payments:v1:" + user.id + ":order";
  const [restoredAttempt] = useState(() => restorePaymentAttempt(sessionRead(attemptKey)));
  const attemptRef = useRef(restoredAttempt);
  const saveAttempt = useCallback((value: SavedPaymentAttempt | null) => {
    attemptRef.current = value;
    sessionWrite(attemptKey, value ? JSON.stringify(value) : null);
  }, [attemptKey]);
  const [account, setAccount] = useState<AccountData | null>(null);
  const [targetType, setTargetType] = useState<TargetType>(() => restoredAttempt?.targetType ?? "personal");
  const [targetTeamId, setTargetTeamId] = useState(() => restoredAttempt?.teamId ?? manageableTeams[0]?.id ?? "");
  const [amountYuan, setAmountYuan] = useState(() => restoredAttempt?.amountYuan ?? "10.00");
  const [mobile, setMobile] = useState(() => restoredAttempt?.mobile ?? window.matchMedia("(max-width: 640px)").matches);
  const [orders, setOrders] = useState<PaymentOrder[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [selectedOrder, setSelectedOrder] = useState<PaymentOrder | null>(null);
  const [accountError, setAccountError] = useState("");
  const [ordersError, setOrdersError] = useState("");
  const [orderError, setOrderError] = useState("");
  const [draftError, setDraftError] = useState("");
  const [busy, setBusy] = useState<"load" | "order" | "reconcile" | "mode" | "more" | null>(null);
  const [orderLoading, setOrderLoading] = useState(true);
  const pending = useRef(false);
  const mounted = useRef(true);
  const ordersVersion = useRef(0);
  const orderQuery = new URLSearchParams({ targetType });
  if (targetType === "team") orderQuery.set("teamId", targetTeamId);
  const ordersPath = "/payments/orders?" + orderQuery.toString();
  const selectedNo = selectedOrder?.outTradeNo ?? "";
  const now = Date.now();
  const selectedPhase = selectedOrder ? paymentPhase(selectedOrder, now) : null;
  const selectedExpiresAt = selectedOrder ? Date.parse(selectedOrder.expiresAt) : 0;
  const [, updateDeadline] = useState(0);
  let nextDeadline = selectedPhase === "pending" ? selectedExpiresAt : Infinity;
  for (const order of orders) {
    const deadline = Date.parse(order.expiresAt);
    if (order.status === "pending" && deadline > now) nextDeadline = Math.min(nextDeadline, deadline);
  }

  useEffect(() => {
    if (!Number.isFinite(nextDeadline)) return;
    // 订单列表原先只在下一次读数时更新；一次本地定时器即可让所有同一时刻到期的订单切换显示。
    const timer = window.setTimeout(() => updateDeadline((n) => n + 1), Math.max(0, nextDeadline - Date.now()));
    return () => window.clearTimeout(timer);
  }, [nextDeadline]);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const loadAccount = useCallback(async (signal?: AbortSignal): Promise<boolean> => {
    try {
      const data = await api<AccountData>("/payments/account", { signal });
      if (!mounted.current || signal?.aborted) return false;
      setAccount(data); setAccountError(""); return true;
    } catch (reason) {
      if (mounted.current && !signal?.aborted) setAccountError(reason instanceof Error ? reason.message : "读取账户余额失败");
      return false;
    }
  }, []);

  const loadOrders = useCallback(async (signal?: AbortSignal, cursor?: string): Promise<void> => {
    const version = ++ordersVersion.current;
    if (targetType === "team" && !targetTeamId) { setOrders([]); setNextCursor(null); setOrderLoading(false); return; }
    if (!cursor) setOrderLoading(true);
    try {
      const data = await api<{ orders: PaymentOrder[]; nextCursor: string | null }>(ordersPath + (cursor ? "&cursor=" + encodeURIComponent(cursor) : ""), { signal });
      if (!mounted.current || signal?.aborted || version !== ordersVersion.current) return;
      setOrders((old) => {
        const fresh = data.orders.map((item) => mergeOrder(old.find((existing) => existing.id === item.id), item));
        return cursor ? [...old, ...fresh.filter((item) => !old.some((existing) => existing.id === item.id))] : fresh;
      });
      setNextCursor(data.nextCursor); setOrdersError("");
    } catch (reason) {
      if (mounted.current && !signal?.aborted && version === ordersVersion.current) setOrdersError(reason instanceof Error ? reason.message : "读取充值记录失败");
    } finally { if (mounted.current && !signal?.aborted && version === ordersVersion.current) setOrderLoading(false); }
  }, [ordersPath, targetTeamId, targetType]);

  const applyOrder = useCallback((next: PaymentOrder): void => {
    if (!mounted.current) return;
    setSelectedOrder((old) => mergeOrder(old, next));
    setOrders((old) => old.map((item) => item.outTradeNo === next.outTradeNo ? mergeOrder(item, next) : item));
    sessionWrite(orderKey, next.outTradeNo); setOrderError("");
    // 查询历史订单也会进入这里，只能移除该订单自己绑定的请求编号。
    if (next.status !== "pending" && attemptRef.current?.outTradeNo === next.outTradeNo) saveAttempt(null);
  }, [saveAttempt, orderKey]);

  const loadSelectedOrder = useCallback(async (orderNo: string, signal?: AbortSignal) => {
    try {
      const data = await api<{ order: PaymentOrder }>("/payments/orders/" + encodeURIComponent(orderNo), { signal });
      if (!signal?.aborted && sessionRead(orderKey) === orderNo) applyOrder(data.order);
    } catch (reason) {
      if (mounted.current && !signal?.aborted) setOrderError(reason instanceof Error ? reason.message : "读取当前订单失败，请重试");
    }
  }, [applyOrder, orderKey]);

  useEffect(() => {
    const controller = new AbortController();
    void loadAccount(controller.signal);
    return () => controller.abort();
  }, [loadAccount]);
  useEffect(() => {
    const controller = new AbortController();
    setOrders([]); setNextCursor(null); setOrdersError("");
    void loadOrders(controller.signal);
    return () => controller.abort();
  }, [loadOrders]);
  useEffect(() => {
    const orderNo = sessionRead(orderKey);
    if (!orderNo) return;
    const controller = new AbortController();
    void loadSelectedOrder(orderNo, controller.signal);
    return () => controller.abort();
  }, [loadSelectedOrder, orderKey]);

  useEffect(() => {
    if (!selectedNo || (selectedPhase !== "pending" && selectedPhase !== "expired")) return;
    const waitingForPayment = selectedPhase === "pending";
    const pollInterval = waitingForPayment ? 10_000 : 60_000;
    let stopped = false;
    let timer: number | undefined;
    let controller: AbortController | undefined;
    const stopRequest = (): void => { if (timer !== undefined) window.clearTimeout(timer); controller?.abort(); };
    const poll = async (): Promise<void> => {
      if (stopped || document.visibilityState !== "visible") return;
      if (waitingForPayment && Date.now() >= selectedExpiresAt) { updateDeadline((n) => n + 1); return; }
      // 页面恢复可见时会启动新请求，已取消的旧请求只能检查自己的 signal。
      const requestController = new AbortController();
      controller = requestController;
      try {
        // 到期后仍只读平台订单状态，由后台核对支付宝结果。
        const data = await api<{ order: PaymentOrder }>("/payments/orders/" + encodeURIComponent(selectedNo), { signal: requestController.signal });
        if (stopped || requestController.signal.aborted) return;
        applyOrder(data.order);
        if (data.order.status === "paid") {
          void loadAccount();
          void loadOrders();
          void refreshSession().catch(() => {
            if (mounted.current) setAccountError("已确认入账，但团队余额刷新失败，请重新载入");
          });
        }
        if (data.order.status !== "pending") return;
      } catch (reason) {
        if (stopped || requestController.signal.aborted) return;
        setOrderError(reason instanceof Error ? reason.message : "订单状态更新失败，请手动刷新");
      }
      if (!stopped && document.visibilityState === "visible") timer = window.setTimeout(() => void poll(), pollInterval);
    };
    const onVisibility = (): void => {
      stopRequest();
      if (document.visibilityState === "visible") void poll();
    };
    document.addEventListener("visibilitychange", onVisibility);
    if (document.visibilityState === "visible") timer = window.setTimeout(() => void poll(), pollInterval);
    return () => { stopped = true; stopRequest(); document.removeEventListener("visibilitychange", onVisibility); };
  }, [applyOrder, loadAccount, loadOrders, refreshSession, selectedNo, selectedPhase, selectedExpiresAt, updateDeadline]);

  const refresh = async (): Promise<void> => {
    if (pending.current) return;
    pending.current = true; setBusy("load");
    try { await Promise.all([loadAccount(), loadOrders(), selectedNo && loadSelectedOrder(selectedNo), refreshSession().catch(() => setAccountError("团队余额刷新失败，请稍后重试"))]); }
    finally { pending.current = false; if (mounted.current) setBusy(null); }
  };
  const saveMode = async (next: AccountMode): Promise<void> => {
    if (pending.current || !account || next === account.mode) return;
    pending.current = true; setBusy("mode"); setDraftError("");
    try {
      await api("/payments/account", { method: "PUT", body: JSON.stringify({ mode: next }) });
      if (!mounted.current) return;
      await loadAccount(); await refreshSession(); toastOk("已保存消费账户归属");
    } catch (reason) { if (mounted.current) setDraftError(reason instanceof Error ? reason.message : "切换消费账户失败"); }
    finally { pending.current = false; if (mounted.current) setBusy(null); }
  };
  const createOrder = async (testPayment = false): Promise<void> => {
    if (pending.current || !account?.enabled) return;
    const amount = testPayment && canManagePlatform ? "0.01" : paymentAmount(amountYuan);
    if (!amount || (testPayment && !canManagePlatform)) { setDraftError("充值金额为 1–100000 元，最多两位小数"); return; }
    if (targetType === "team" && !manageableTeams.some((item) => item.id === targetTeamId)) { setDraftError("请选择你有管理权限的有效团队"); return; }
    pending.current = true; setBusy("order"); setDraftError("");
    try {
      const draft: Omit<PaymentAttempt, "requestId"> = { targetType, ...(targetType === "team" ? { teamId: targetTeamId } : {}), amountYuan: amount, testPayment, mobile };
      const reusableAttempt = attemptRef.current && sameAttempt(attemptRef.current, draft) &&
        !(selectedPhase === "expired" && attemptRef.current.outTradeNo === selectedOrder?.outTradeNo);
      const attempt = reusableAttempt ? attemptRef.current! : { ...draft, requestId: crypto.randomUUID() };
      attemptRef.current = attempt; sessionWrite(attemptKey, JSON.stringify(attempt));
      // outTradeNo 只用于关联本地草稿，发送给服务端会被下单接口拒绝。
      const data = await api<{ order: PaymentOrder; payUrl: string }>("/payments/orders", { method: "POST", body: JSON.stringify({ ...draft, requestId: attempt.requestId }) });
      if (!mounted.current) return;
      saveAttempt({ ...attempt, outTradeNo: data.order.outTradeNo });
      applyOrder(data.order);
      if (data.order.status === "paid") { await loadAccount(); await loadOrders(); return; }
      if (data.order.status !== "pending") { setDraftError("该次订单已关闭。修改充值金额后可创建新订单；历史订单可继续查询。"); return; }
      // 只允许跳转支付宝官方网关，避免服务端或代理返回异常URL将用户带离可信收银台。
      const url = alipayURL(data.payUrl);
      window.location.assign(url);
    } catch (reason) {
      if (mounted.current && (reason as ApiError)?.reason === "order_expired") {
        saveAttempt(null);
        setDraftError("上一笔订单已超过付款截止时间，正在等待支付结果核对。再次点击将创建一笔新的 30 分钟订单。");
      } else if (mounted.current) {
        setDraftError((reason instanceof Error ? reason.message : "创建支付订单失败") + "；当前草稿的请求编号已保留，重试将核对同一次订单。");
      }
    } finally { pending.current = false; if (mounted.current) setBusy(null); }
  };
  const reconcile = async (order: PaymentOrder): Promise<void> => {
    if (pending.current) return;
    pending.current = true; setBusy("reconcile"); setOrderError("");
    try {
      const data = await api<{ order: PaymentOrder }>("/payments/orders/" + encodeURIComponent(order.outTradeNo) + "/reconcile", { method: "POST" });
      if (!mounted.current) return;
      applyOrder(data.order);
      await Promise.all([loadAccount(), loadOrders(), refreshSession().catch(() => setAccountError("已获取订单状态，但团队余额刷新失败，请重新载入"))]);
      if (data.order.status === "paid") toastOk("支付宝付款已确认，款项已入账");
      else if (data.order.status === "closed") toastOk("支付宝已确认订单关闭");
      else toastOk("尚未确认付款，订单保持待确认状态");
    } catch (reason) { if (mounted.current) setOrderError(reason instanceof Error ? reason.message : "支付宝查单失败，请稍后重试"); }
    finally { pending.current = false; if (mounted.current) setBusy(null); }
  };
  const moreOrders = async (): Promise<void> => {
    if (pending.current || !nextCursor) return;
    pending.current = true; setBusy("more");
    try { await loadOrders(undefined, nextCursor); } finally { pending.current = false; if (mounted.current) setBusy(null); }
  };

  const mode = account?.mode ?? "personal";
  // 账本返回八位定点值，余额与到账读数只在展示时格式化；支付提交仍使用原始金额。
  const balance = mode === "personal" ? account?.personal?.balanceCredits ?? "0.00000000" : account?.team?.balanceCredits;
  const targetName = targetType === "personal" ? "本人个人账户" : manageableTeams.find((item) => item.id === targetTeamId)?.name ?? "请选择团队";
  const selectedTargetName = selectedOrder?.targetType === "personal" ? "本人个人账户" : teams.find((item) => item.id === selectedOrder?.teamId)?.name ?? "团队 " + (selectedOrder?.teamId ?? "");
  const locked = busy !== null;
  return <div className="payments-page">
    <header className="page-head"><div><p className="eyebrow">账户 / 支付宝充值</p><PageTitle icon={HandCoins}>充值与余额</PageTitle></div><button className="btn btn-ghost btn-sm" type="button" disabled={locked} onClick={() => void refresh()}><Glyph icon={RefreshCw} size={13} />重新载入</button></header>
    {accountError ? <Notice tone="stop" k="余额读取失败">{accountError}。当前余额可能未更新，请重新载入。</Notice> : null}
    {account ? <section className="pane"><div className="pane-h"><h2>消费账户</h2><Chip tone={account.enabled ? "ok" : "mute"}>{account.enabled ? "支付宝充值已开放" : "支付宝充值未开放"}</Chip></div><div className="pane-b">
      <div className="payments-readouts"><div><span className="field-label">本人个人余额</span><strong>{formatCreditsDisplay(account.personal?.balanceCredits ?? "0")} <small>credit</small></strong></div><div><span className="field-label">当前消费余额 · {mode === "personal" ? "个人" : "团队"}</span><strong>{balance == null ? "—" : formatCreditsDisplay(balance)} <small>credit</small></strong></div></div>
      <label className="field"><span className="field-label">消费归属（选择后保存）</span><Select ariaLabel="消费账户" value={mode} onChange={(value) => void saveMode(value as AccountMode)} options={[{ value: "personal", label: "个人 · " + (account.personal?.name ?? "本人余额") }, ...(account.team || mode === "team" ? [{ value: "team", label: "团队 · " + (account.team?.name ?? team?.name ?? "当前团队") }] : [])]} disabled={locked} /></label>
      <p className="readout">充值到个人或团队不会自动切换消费账户；消费余额不足时不会自动借用另一个账户。</p>
    </div></section> : !accountError ? <Notice k="账户">正在读取账户余额…</Notice> : null}

    <section className="pane d1"><div className="pane-h"><h2>支付宝充值</h2><span className="readout">1 元 = 1 credit</span></div><div className="pane-b">
      {selectedPhase === "expired" ? <Notice k="付款已到期">上一笔订单正在等待支付结果核对，不要继续使用原付款页面。确认没有付款后，可使用下面的表单创建新订单。</Notice> : null}
      {draftError ? <Notice tone="stop" k="充值未完成">{draftError}</Notice> : null}
      <form onSubmit={(event) => { event.preventDefault(); void createOrder(); }}>
        <div className="payments-grid">
          <label className="field"><span className="field-label">充值对象</span><Select ariaLabel="充值目标" value={targetType} onChange={(value) => setTargetType(value as TargetType)} options={[{ value: "personal", label: "本人 · " + (user.displayName || user.email) }, ...(manageableTeams.length ? [{ value: "team", label: "团队共享余额" }] : [])]} disabled={locked} /></label>
          {targetType === "team" ? <label className="field"><span className="field-label">到账团队</span><Select ariaLabel="充值团队" value={targetTeamId} onChange={setTargetTeamId} options={[{ value: "", label: "请选择团队…" }, ...manageableTeams.map((item) => ({ value: item.id, label: item.name }))]} disabled={locked} /></label> : null}
          <label className="field"><span className="field-label">充值金额（元）</span><input className="input num" aria-label="充值金额（元）" inputMode="decimal" value={amountYuan} onChange={(event) => setAmountYuan(event.target.value)} placeholder="最低 1.00" disabled={locked} required /></label>
        </div>
        <p className="readout">到账对象：{targetName}。普通充值金额 1–100000 元，最多两位小数。</p>
        <div className="form-row payments-actions"><label className="form-row"><input type="checkbox" checked={mobile} onChange={(event) => setMobile(event.target.checked)} disabled={locked} />使用手机收银台</label><button className="btn" type="submit" disabled={locked || !account?.enabled}><Glyph icon={ExternalLink} size={14} />{busy === "order" ? "创建订单中…" : selectedPhase === "expired" ? "创建新订单" : "前往支付宝付款"}</button></div>
      </form>
      {canManagePlatform ? <div className="payments-test"><h3>小额实付测试</h3><p className="readout">向「{targetName}」实际支付 0.01 元，确认后增加 0.01 credit。使用当前配置的支付宝环境。</p><button className="btn btn-ghost" type="button" disabled={locked || !account?.enabled} onClick={() => void createOrder(true)}>0.01 元支付测试</button></div> : null}
    </div></section>

    {orderError ? <Notice tone="stop" k="订单核对失败">{orderError}。状态尚未更新，请重试查询。</Notice> : null}
    {selectedOrder ? <section className="pane d1"><div className="pane-h"><h2>当前支付订单</h2><Chip tone={paymentStatusText[selectedPhase ?? selectedOrder.status].tone}>{paymentStatusText[selectedPhase ?? selectedOrder.status].label}</Chip></div><div className="pane-b">
      <p className="readout payments-order-id">订单 {selectedOrder.outTradeNo}</p><p>¥{selectedOrder.amountYuan} → {formatCreditsDisplay(selectedOrder.creditAmount)} credit · {selectedTargetName}</p>
      {selectedPhase === "pending" ? <><Notice k="等待付款">请在支付宝完成付款。款项确认以支付宝通知或主动查单结果为准。</Notice><p className="readout">付款截止：{formatShanghaiTime(selectedOrder.expiresAt)}。</p></> : selectedPhase === "expired" ? <><Notice k="等待可信核对">付款期限已过，平台会核对支付宝结果。到期时间本身不能证明款项未付。</Notice><p className="readout">付款截止：{formatShanghaiTime(selectedOrder.expiresAt)}。</p></> : selectedOrder.status === "paid" ? <Notice k="已确认入账">支付宝付款已确认，该订单已增加 {formatCreditsDisplay(selectedOrder.creditAmount)} credit。</Notice> : <Notice k="已关闭">支付宝已确认该订单关闭。</Notice>}
      {selectedOrder.status !== "paid" ? <button className="btn btn-ghost" type="button" disabled={locked} onClick={() => void reconcile(selectedOrder)}><Glyph icon={RefreshCw} size={14} />{busy === "reconcile" ? "正在查询…" : selectedOrder.status === "closed" ? "重新核对支付宝" : "查询支付宝并核对"}</button> : null}
    </div></section> : null}

    <section className="pane d1"><div className="pane-h"><h2>充值记录 · {targetType === "personal" ? "本人" : targetName}</h2><span className="readout">{orders.length} 条</span></div>
      {ordersError ? <Notice tone="stop" k="记录读取失败">{ordersError}。请重新载入。</Notice> : null}
      <div className="table-scroll"><table className="table"><thead><tr><th>商户订单号</th><th>金额</th><th>到账</th><th>目标</th><th>状态</th><th>创建时间</th><th>操作</th></tr></thead><tbody>{orders.map((order) => <OrderRow key={order.id} order={order} now={now} disabled={locked} onReconcile={(next) => void reconcile(next)} />)}{orders.length === 0 ? <tr><td colSpan={7} className="readout">{orderLoading ? "正在读取充值记录…" : ordersError ? "充值记录暂不可用。" : "暂无充值记录。"}</td></tr> : null}</tbody></table></div>
      {nextCursor ? <div className="pane-b"><button className="btn btn-ghost" type="button" disabled={locked} onClick={() => void moreOrders()}>{busy === "more" ? "读取中…" : "更多订单"}</button></div> : null}
    </section>
    {canManagePlatform ? <Suspense fallback={null}><PaymentConfigPanel onSaved={() => void loadAccount()} /></Suspense> : null}
  </div>;
}
