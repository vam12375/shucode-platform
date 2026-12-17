import { MICRO_CREDITS_PER_CREDIT, formatCreditsDisplay } from "@shucode-platform/contracts/credits";
import { Activity, Building2, Coins, MonitorSmartphone, Rocket, UserRound, Wallet } from "lucide-react";
import { useEffect, useState, type CSSProperties } from "react";
import { useAuth, type AuthState } from "../auth.js";
import { api, sharedGet } from "../api.js";
import { resolveUsageChartRange } from "../usage-range.js";
import { useCountUp } from "./Gauge.js";
import { Glyph } from "./Icon.js";
import { Select } from "./Select.js";

interface DailyUsage {
  bucketStart: string;
  requests: number;
  creditsMicro: number;
}

interface DeviceSummary {
  total: number;
  recentlyActive: number;
}

interface AppVersion {
  tag: string;
  subject?: string;
}

interface LiveOverview {
  requests: number;
  errorRequests: number;
  p95LatencyMs: number | null;
}

interface RailData {
  requests: number;
  creditsMicro: number;
  avgRequests: number;
  avgCredits: number;
  activeDevices: number;
  totalDevices: number;
}

const EMPTY: RailData = {
  requests: 0,
  creditsMicro: 0,
  avgRequests: 0,
  avgCredits: 0,
  activeDevices: 0,
  totalDevices: 0,
};

async function loadRail(teamId: string, signal: AbortSignal): Promise<RailData> {
  const range = resolveUsageChartRange("14d");
  const query = new URLSearchParams({ teamId, from: range.queryFrom, to: range.queryTo, granularity: "day" });
  // 一次上海日分桶即可得到今日和 14 日基线，避免两次读取用量明细、价格与模型选项。
  const [{ series }, devicesRes] = await Promise.all([
    sharedGet<{ series: DailyUsage[] }>(`/usage/series?${query}`, { signal }),
    sharedGet<DeviceSummary>(`/devices/stats?teamId=${encodeURIComponent(teamId)}`, { signal }),
  ]);
  const today = series.find(row => row.bucketStart === `${range.to}T00:00:00`);
  return {
    requests: today?.requests ?? 0,
    creditsMicro: today?.creditsMicro ?? 0,
    avgRequests: series.reduce((sum, row) => sum + row.requests, 0) / 14,
    avgCredits: series.reduce((sum, row) => sum + row.creditsMicro, 0) / 14,
    activeDevices: devicesRes.recentlyActive,
    totalDevices: devicesRes.total,
  };
}

interface ReadoutProps {
  overview?: boolean;
  onAlerts?: (count: number | null) => void;
}

/** 叶子化数字进位：避免 3 路 rAF 每帧触发整个 ScopedReadout（含团队 Select）重渲染。 */
function CountUpReading({ value, decimals = 0 }: { value: number; decimals?: number }) {
  return <>{useCountUp(value, decimals)}</>;
}

/** 顶部读数条（签名元素）：今日请求 / 今日积分 / 活跃设备 / 生效版本，数值带进位动效。 */
export function ReadoutRail({ onAlerts, overview }: ReadoutProps = {}) {
  const auth = useAuth();
  // 切换范围后旧读数和进位动画会残留到新响应返回。只重建内部读数，保留面板展开状态。
  const scope = JSON.stringify([auth.teamId, auth.user.id, auth.canManagePlatform, auth.canManageTeam]);
  return (
    <details className="dock-readout">
      <ScopedReadout key={scope} auth={auth} onAlerts={onAlerts} overview={overview} />
    </details>
  );
}

function ScopedReadout({ auth, onAlerts, overview }: ReadoutProps & { auth: AuthState }) {
  const { canManagePlatform, canManageTeam, teamId, team, teams, selectTeam, user, refreshSession } = auth;
  const [data, setData] = useState<RailData | null>(null);
  const [version, setVersion] = useState<AppVersion | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [live, setLive] = useState<LiveOverview | null>(null);
  const [alerts, setAlerts] = useState<number | null>(null);
  const [retry, setRetry] = useState(0);
  const [liveFailed, setLiveFailed] = useState(false);
  // 仅当读数条与总览一起挂载时共享初始请求。切换路由和每分钟刷新都不应拉取整份总览。
  const [startedOnOverview] = useState(overview === true);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    let loading = false;
    let lastRefresh = 0;
    const refresh = async (updateSession: boolean) => {
      if (document.hidden || loading || signal.aborted) return;
      lastRefresh = Date.now();
      loading = true;
      const tasks: Promise<void>[] = [
        api<AppVersion>("/version", { signal }).then(setVersion).catch(() => { if (!signal.aborted) setVersion(null); }),
        loadRail(teamId, signal).then((next) => {
          if (signal.aborted) return;
          setData(next);
          setLoadError(null);
        }).catch((error: unknown) => {
          if (signal.aborted) return;
          setData(null);
          setLoadError(error instanceof Error ? error.message : "读数加载失败");
        }),
      ];
      if (canManagePlatform) {
        const hourly = startedOnOverview && !updateSession && retry === 0
          ? sharedGet<{ topologyOps: LiveOverview }>("/ops/dashboard?period=30d", { signal }).then(data => data.topologyOps)
          : sharedGet<LiveOverview>("/ops/overview?hours=1", { signal });
        tasks.push(
          hourly.then(next => { if (!signal.aborted) { setLive(next); setLiveFailed(false); } })
            .catch(() => { if (!signal.aborted) { setLive(null); setLiveFailed(true); } }),
          api<{ alerts: { id: string }[] }>("/ops/alerts?status=open&limit=200", { signal })
            .then(next => { if (!signal.aborted) { setAlerts(next.alerts.length); onAlerts?.(next.alerts.length); } })
            .catch(() => { if (!signal.aborted) { setAlerts(null); onAlerts?.(null); } }),
        );
      }
      if (updateSession) tasks.push(refreshSession().catch(() => {}));
      await Promise.all(tasks);
      loading = false;
    };
    void refresh(false);
    const onVisible = () => {
      if (Date.now() - lastRefresh >= 60_000) void refresh(true);
    };
    const timer = window.setInterval(onVisible, 60_000);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      controller.abort();
      document.removeEventListener("visibilitychange", onVisible);
      window.clearInterval(timer);
    };
  }, [canManagePlatform, teamId, onAlerts, refreshSession, retry, startedOnOverview]);

  const displayed = data ?? EMPTY;

  const ratio = (value: number, baseline: number) =>
    baseline > 0 ? Math.min(value / baseline, 1) : 0;
  const requestWidth = `${(ratio(displayed.requests, displayed.avgRequests) * 100).toFixed(1)}%`;
  const creditWidth = `${(ratio(displayed.creditsMicro, displayed.avgCredits) * 100).toFixed(1)}%`;
  const deviceWidth = `${(ratio(displayed.activeDevices, displayed.totalDevices) * 100).toFixed(1)}%`;
  // 团队余额按 credit 展示，进度条表示剩余额度占总额度的比例。
  // 原实现固定 100%/0%，与真实余额无关；近额时填充转为信号色。
  const quotaCredits = Number(team?.quotaCredits ?? 0);
  const remainingCredits = team
    ? quotaCredits - Number(team.usedCredits)
    : 0;
  const remainingPercent =
    team?.unlimited === true
      ? 100
      : quotaCredits > 0
        ? Math.max(0, Math.min((remainingCredits / quotaCredits) * 100, 100))
        : 0;
  const balanceWidth = `${remainingPercent.toFixed(1)}%`;
  const balanceLow = Boolean(
    !canManagePlatform && team && !team.unlimited && remainingPercent <= 10,
  );
  // 只有 root 或多团队用户需要切换;单团队展示静态团队名,避免无意义的单选项下拉。
  const showScopeSelect = canManagePlatform || teams.length > 1;

  return (
    <>
      <summary className="island" aria-label="查看实时读数与切换团队" title={canManagePlatform ? "全平台近 1 小时读数 · 点击查看今日读数或切换范围" : "今日读数 · 点击切换团队"}>
        <i className={loadError || liveFailed ? "live error" : canManagePlatform && !live ? "live pending" : "live"} aria-hidden="true" />
        {canManagePlatform ? <>
          <span>请求/时 <b>{live ? live.requests.toLocaleString("en-US") : "—"}</b></span>
          <span>错误 <b>{live && live.requests > 0 ? `${(live.errorRequests / live.requests * 100).toFixed(2)}%` : "—"}</b></span>
          <span className="opt">P95 <b>{live?.p95LatencyMs !== null && live?.p95LatencyMs !== undefined ? `${(live.p95LatencyMs / 1000).toFixed(2)}s` : "—"}</b></span>
          <span className="opt bad">告警 <b>{alerts ?? "—"}</b></span>
        </> : <>
          <span>今日请求 <b>{data ? displayed.requests.toLocaleString("en-US") : "—"}</b></span>
          <span>credit <b>{data ? formatCreditsDisplay(displayed.creditsMicro / MICRO_CREDITS_PER_CREDIT) : "—"}</b></span>
        </>}
      </summary>
    <header
      className={canManagePlatform ? "rail" : "rail rail-with-balance"}
      aria-label={
        canManagePlatform
          ? "平台实时读数"
          : canManageTeam
            ? "团队实时读数"
            : "本人实时读数"
      }
    >
      <div className="read scope">
        <div className="label">
          <Glyph icon={Building2} size={12} strokeWidth={2} />
          {canManagePlatform ? "查看范围" : "当前团队"}
        </div>
        {showScopeSelect ? (
          <Select
            ariaLabel={canManagePlatform ? "切换查看范围" : "切换当前团队"}
            style={{ width: "100%" }}
            value={teamId}
            onChange={selectTeam}
            options={[
              ...(canManagePlatform ? [{ value: "", label: "全平台" }] : []),
              ...teams.map((item) => ({ value: item.id, label: item.name })),
            ]}
          />
        ) : (
          <div className="scope-value" title={team?.name}>
            {team?.name ?? "尚未加入团队"}
          </div>
        )}
        {loadError ? (
          <button
            className="btn btn-sm"
            type="button"
            title={loadError}
            style={{ marginTop: 6, width: "100%" }}
            onClick={() => setRetry(value => value + 1)}
          >
            读数加载失败 · 重试
          </button>
        ) : null}
      </div>
      <div className="read" title="今日请求相对近 14 日均值">
        <div className="label">
          <Glyph icon={Activity} size={12} strokeWidth={2} />
          今日请求
        </div>
        <div className="value">
          {data ? (
            <>
              <CountUpReading value={displayed.requests} decimals={0} />
              <span className="unit">次</span>
            </>
          ) : (
            "—"
          )}
        </div>
        <div
          className="mini"
          aria-hidden="true"
          style={{ "--w": requestWidth } as CSSProperties}
        >
          <i />
        </div>
      </div>
      <div className="read" title="今日积分相对近 14 日均值">
        <div className="label">
          <Glyph icon={Coins} size={12} strokeWidth={2} />
          今日积分
        </div>
        <div className="value">
          {data ? (
            <>
              <CountUpReading value={displayed.creditsMicro / MICRO_CREDITS_PER_CREDIT} decimals={2} />
              <span className="unit">credit</span>
            </>
          ) : (
            "—"
          )}
        </div>
        <div
          className="mini"
          aria-hidden="true"
          style={{ "--w": creditWidth } as CSSProperties}
        >
          <i />
        </div>
      </div>
      <div className="read" title="近 24 小时有调用且未吊销的设备数">
        <div className="label">
          <Glyph icon={MonitorSmartphone} size={12} strokeWidth={2} />
          {canManagePlatform ? "活跃设备" : "本人活跃设备"}
        </div>
        <div className="value">
          {data ? (
            <>
              <CountUpReading value={displayed.activeDevices} decimals={0} />
              <span className="unit">台</span>
            </>
          ) : (
            "—"
          )}
        </div>
        <div
          className="mini"
          aria-hidden="true"
          style={{ "--w": deviceWidth } as CSSProperties}
        >
          <i />
        </div>
      </div>
      {!canManagePlatform ? (
        <div
          className="read"
          title={team
            ? team.unlimited
              ? "团队额度不限"
              : `剩余 ${formatCreditsDisplay(remainingCredits)} / ${formatCreditsDisplay(quotaCredits)} credit`
            : undefined}
        >
          <div className="label">
            <Glyph icon={team ? Wallet : UserRound} size={12} strokeWidth={2} />
            {team ? "团队余额" : "当前账户"}
          </div>
          <div className="value">
            {team
              ? team.unlimited
                ? "不限"
                : <>{formatCreditsDisplay(remainingCredits)}<span className="unit">credit</span></>
              : user.email.split("@")[0]}
          </div>
          <div className="mini" aria-hidden="true" style={{ "--w": team ? balanceWidth : "0%" } as CSSProperties}>
            <i className={balanceLow ? "hot" : undefined} />
          </div>
        </div>
      ) : null}
      <div className="read version" title={canManagePlatform ? version?.subject : undefined}>
        <div className="label">
          <Glyph icon={Rocket} size={12} strokeWidth={2} />
          生效版本
        </div>
        <div className="value">{version?.tag || "—"}</div>
        <div className="mini" aria-hidden="true" style={{ "--w": version?.tag ? "100%" : "0%" } as CSSProperties}>
          <i />
        </div>
        {canManagePlatform && version?.subject ? (
          <div className="note" title={version.subject}>{version.subject}</div>
        ) : null}
      </div>
    </header>
    </>
  );
}
