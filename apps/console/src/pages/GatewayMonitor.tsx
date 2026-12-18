import { useCallback, useEffect, useState } from "react";
import { api } from "../api.js";
import { Chip, type ChipTone } from "../components/StatusChip.js";
import { formatShanghaiTime } from "../time.js";
import { useOpsPolling } from "./useOpsPolling.js";
import "./gateway-monitor.css";

interface GatewaySnapshot {
  sampledAt: string;
  active: number;
  limit: number;
  queued: number;
  queueLimit: number;
  waitSeconds: number;
  rejected: number;
  timedOut: number;
  egressMbps: number | null;
  capacityMbps: number;
  pauseMbps: number;
  resumeMbps: number;
  paused: boolean;
  ttftP95Ms: number;
  ttftSamples: number;
  streams: number;
  stalled: number;
  interrupted: number;
}

type GatewayReport =
  | { status: "unconfigured" | "missing" | "error" | "loading" }
  | { status: "stale"; sampledAt: string }
  | { status: "live"; snapshot: GatewaySnapshot; validForMs: number };

const count = (value: number) => value.toLocaleString("en-US");
const mbps = (value: number) => value.toLocaleString("en-US", { maximumFractionDigits: 2 });
const rate = (n: number, total: number) => total ? `${(100 * n / total).toFixed(1)}%` : "—";

function pressure(s: GatewaySnapshot): [ChipTone, string] {
  if (s.queueLimit > 0 && s.queued >= s.queueLimit) return ["stop", "队列已满"];
  if (s.paused) return ["hot", "出口压力高 · 暂停放行"];
  if (s.queued) return ["hot", "正在排队"];
  if (s.active >= s.limit) return ["hot", "并发已满"];
  if (s.egressMbps == null && s.capacityMbps > 0) return ["hot", "仅并发保护"];
  return ["ok", "正常放行"];
}

function Egress({ sample: s }: { sample: GatewaySnapshot }) {
  const configured = s.capacityMbps > 0;
  const position = (value: number) => `${Math.min(100, 100 * value / s.capacityMbps)}%`;
  return (
    <div className="gateway-egress">
      <div className="gateway-label">
        <h3>宿主机出口</h3>
        <span>含其他服务流量</span>
      </div>
      <p className="gateway-number">
        {s.egressMbps == null ? "—" : mbps(s.egressMbps)}
        <small>{configured ? ` / ${mbps(s.capacityMbps)}` : ""} Mbps</small>
      </p>
      {configured && (
        <>
          <div className="gateway-ruler" aria-hidden="true">
            {s.egressMbps != null && <span style={{ clipPath: `inset(0 calc(100% - ${position(s.egressMbps)}) 0 0)` }} />}
            <i className="gateway-resume" style={{ left: position(s.resumeMbps) }} />
            <i className="gateway-pause" style={{ left: position(s.pauseMbps) }} />
          </div>
          <div className="gateway-thresholds">
            <span>低水位 {mbps(s.resumeMbps)} · 分批恢复</span>
            <span>高水位 {mbps(s.pauseMbps)} · 暂停放行</span>
          </div>
        </>
      )}
      {s.egressMbps == null && <p className="gateway-caution">出口采样不可用{configured && "，当前仅按并发限制放行"}。</p>}
      {!configured && <p>未启用带宽保护，仅按并发限制放行。</p>}
      {s.paused && <p className="gateway-caution">出口压力高，等待速率回落至低水位。</p>}
    </div>
  );
}

function Quality({ sample: s }: { sample: GatewaySnapshot }) {
  return (
    <div className="gateway-quality">
      <div className="gateway-label">
        <h3>流式响应 · 最近 60 秒</h3>
        <span>{s.streams ? `已结束 ${count(s.streams)} 条` : "暂无已结束的流"}</span>
      </div>
      <dl>
        <div>
          <dt>首字 TTFT P95</dt>
          <dd className="gateway-number">{s.ttftSamples ? count(s.ttftP95Ms) : "—"}<small> ms</small></dd>
          <dd>{s.ttftSamples ? `${count(s.ttftSamples)} 条 · 含排队` : "暂无首字样本"}</dd>
        </div>
        <div>
          <dt>停顿率</dt>
          <dd className="gateway-number">{rate(s.stalled, s.streams)}</dd>
          <dd>{s.streams ? `${count(s.stalled)} 条 · ≥ 1 秒` : "暂无样本"}</dd>
        </div>
        <div>
          <dt>断流率</dt>
          <dd className="gateway-number">{rate(s.interrupted, s.streams)}</dd>
          <dd>{s.streams ? `${count(s.interrupted)} 条中断` : "暂无样本"}</dd>
        </div>
      </dl>
    </div>
  );
}

export function GatewayReadings({ report }: { report: GatewayReport }) {
  const s = report.status === "live" ? report.snapshot : null;
  const [tone, label] = s ? pressure(s) : [undefined, ""];
  return (
    <section className="polar-panel gateway-monitor" aria-label="网关实时监控">
      <header className="polar-panel-head">
        <div className="gateway-title">
          <h2>网关实时监控</h2>
          {s && <Chip tone={tone}>{label}</Chip>}
        </div>
        {s && <span>网关视角 · 上海时间 <time dateTime={s.sampledAt}>{formatShanghaiTime(s.sampledAt).slice(11)}</time></span>}
      </header>
      {s ? (
        <>
          <div className="gateway-instruments">
            <Egress sample={s} />
            <div className="gateway-admission">
              <h3>请求压力 · 本实例</h3>
              <dl>
                <div>
                  <dt>活跃</dt>
                  <dd className="gateway-number">{count(s.active)}<small> / {count(s.limit)}</small></dd>
                  <dd>并发占用 {rate(s.active, s.limit)}</dd>
                </div>
                <div>
                  <dt>排队</dt>
                  <dd className="gateway-number">{count(s.queued)}<small> / {count(s.queueLimit)}</small></dd>
                  <dd>{s.queueLimit ? `最多等 ${count(s.waitSeconds)} 秒` : "超限即拒绝"}</dd>
                </div>
              </dl>
            </div>
            <Quality sample={s} />
          </div>
          <footer>
            <span>本实例启动以来 · 队满拒绝 {count(s.rejected)} 次 · 排队超时 {count(s.timedOut)} 次</span>
            <span>首字按网关首次写出文字计，停顿和断流按已结束的流计。</span>
          </footer>
        </>
      ) : (
        <p role="status" className="gateway-message">
          {report.status === "loading" && "正在读取网关数据…"}
          {report.status === "unconfigured" && "未配置网关监控。请设置 GATEWAY_STATS_FILE 并挂载共享目录。"}
          {report.status === "missing" && "尚未收到网关快照。请检查网关运行状态和共享目录。"}
          {report.status === "stale" && `快照已过期。上次采样于上海时间 ${formatShanghaiTime(report.sampledAt)}，请检查网关采集进程和时钟。`}
          {report.status === "error" && "读取网关数据失败，正在自动重试。请检查网络和共享目录权限。"}
        </p>
      )}
    </section>
  );
}

export function GatewayMonitor() {
  const [report, setReport] = useState<GatewayReport>({ status: "loading" });
  const read = useCallback(async (signal: AbortSignal) => {
    if (signal.aborted) return;
    const started = performance.now();
    // 构建目标内的旧浏览器缺少 AbortSignal.any；用独立控制器合并轮询取消与请求超时。
    const controller = new AbortController();
    const abort = () => controller.abort();
    signal.addEventListener("abort", abort, { once: true });
    const timer = setTimeout(abort, 4_000);
    try {
      const next = await api<GatewayReport>("/ops/gateway-stats", {
        cache: "no-store",
        signal: controller.signal,
      });
      if (signal.aborted) return;
      if (next.status === "live") {
        // 服务端给出快照剩余有效期，扣除网络耗时，避免客户端时钟有偏差或请求挂起时继续展示旧读数。
        next.validForMs -= performance.now() - started;
        if (next.validForMs <= 0) return setReport({ status: "stale", sampledAt: next.snapshot.sampledAt });
      }
      setReport(next);
    } finally {
      clearTimeout(timer);
      signal.removeEventListener("abort", abort);
    }
  }, []);
  const { error } = useOpsPolling(read, 2_000);
  useEffect(() => {
    if (report.status !== "live") return;
    const timer = window.setTimeout(() => {
      setReport((current) => current === report ? { status: "stale", sampledAt: report.snapshot.sampledAt } : current);
    }, report.validForMs);
    return () => window.clearTimeout(timer);
  }, [report]);
  return <GatewayReadings report={error ? { status: "error" } : report} />;
}
