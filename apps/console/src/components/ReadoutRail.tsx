import { MICRO_CREDITS_PER_CREDIT, formatCreditsDisplay } from "@shucode-platform/contracts/credits";
import { Activity, Building2, Coins, MonitorSmartphone, Rocket, UserRound, Wallet } from "lucide-react";
import { useCallback, useEffect, useState, type CSSProperties } from "react";
import { useAuth } from "../auth.js";
import { api } from "../api.js";
import {
  shanghaiDateOf,
  shanghaiDayEndUtc,
  shanghaiDayStartUtc,
} from "../time.js";
import { useCountUp } from "./Gauge.js";
import { Glyph } from "./Icon.js";
import { Select } from "./Select.js";

interface UsageAggregate {
  requests: number;
  creditsMicro: number;
}

interface DeviceRow {
  lastUsedAt: string | null;
  revokedAt: string | null;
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

function sumAggregates(rows: UsageAggregate[]): {
  requests: number;
  creditsMicro: number;
} {
  return rows.reduce(
    (sum, row) => ({
      requests: sum.requests + row.requests,
      creditsMicro: sum.creditsMicro + row.creditsMicro,
    }),
    { requests: 0, creditsMicro: 0 },
  );
}

async function loadRail(teamId: string): Promise<RailData> {
  const scope = teamId ? `&teamId=${encodeURIComponent(teamId)}` : "";
  const now = new Date();
  // 展示按上海日期取今日；服务端按 UTC 解析 from/to，必须换算上海日界。
  const today = shanghaiDateOf(now);
  const start = shanghaiDateOf(new Date(now.getTime() - 13 * 86_400_000));
  const [todayUsage, windowUsage, devicesRes] = await Promise.all([
    api<{ aggregates: UsageAggregate[] }>(
      `/usage?from=${shanghaiDayStartUtc(today)}&to=${shanghaiDayEndUtc(today)}${scope}`,
    ),
    api<{ aggregates: UsageAggregate[] }>(
      `/usage?from=${shanghaiDayStartUtc(start)}&to=${shanghaiDayEndUtc(today)}${scope}`,
    ),
    api<{ devices: DeviceRow[] }>(
      `/devices${teamId ? `?teamId=${encodeURIComponent(teamId)}` : ""}`,
    ),
  ]);
  const todaySum = sumAggregates(todayUsage.aggregates);
  const windowSum = sumAggregates(windowUsage.aggregates);
  const activeDevices = devicesRes.devices.filter(
    (device) =>
      !device.revokedAt &&
      device.lastUsedAt &&
      Date.now() - Date.parse(device.lastUsedAt) < 86_400_000,
  ).length;
  return {
    requests: todaySum.requests,
    creditsMicro: todaySum.creditsMicro,
    avgRequests: windowSum.requests / 14,
    avgCredits: windowSum.creditsMicro / 14,
    activeDevices,
    totalDevices: devicesRes.devices.length,
  };
}

/** 顶部读数条（签名元素）：今日请求 / 今日积分 / 活跃设备 / 生效版本，数值带进位动效。 */
export function ReadoutRail({ onAlerts }: { onAlerts?: (count: number | null) => void } = {}) {
  const { canManagePlatform, canManageTeam, teamId, team, teams, selectTeam, user, refreshSession } =
    useAuth();
  const [data, setData] = useState<RailData | null>(null);
  const [version, setVersion] = useState<AppVersion | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [live, setLive] = useState<LiveOverview | null>(null);
  const [alerts, setAlerts] = useState<number | null>(null);
  const [liveFailed, setLiveFailed] = useState(false);

  const refresh = useCallback(() => {
    // 软件版本独立加载，避免用量接口失败时把版本误显示为配置发布序号。
    void api<AppVersion>("/version").then(setVersion).catch(() => setVersion(null));
    if (canManagePlatform) {
      void api<LiveOverview>("/ops/overview?hours=1").then((next) => { setLive(next); setLiveFailed(false); }).catch(() => { setLive(null); setLiveFailed(true); });
      void api<{ alerts: { id: string }[] }>("/ops/alerts?status=open&limit=200").then((next) => { setAlerts(next.alerts.length); onAlerts?.(next.alerts.length); }).catch(() => { setAlerts(null); onAlerts?.(null); });
    }
    loadRail(teamId)
      .then((next) => {
        setData(next);
        setLoadError(null);
      })
      .catch((error: unknown) => {
        // 失败时保留 null，读数显示“—”而不是 0，避免把故障伪装成真实零用量。
        setData(null);
        setLoadError(error instanceof Error ? error.message : "读数加载失败");
      });
  }, [canManagePlatform, teamId, onAlerts]);

  useEffect(() => {
    refresh();
    const timer = window.setInterval(() => {
      refresh();
      // 余额来自会话内团队快照；轮询同时更新快照，避免读数长期停在登录时余额。
      void refreshSession().catch(() => {});
    }, 60_000);
    return () => window.clearInterval(timer);
  }, [refresh, refreshSession]);

  const displayed = data ?? EMPTY;
  const requestsText = useCountUp(displayed.requests, 0);
  const creditsText = useCountUp(displayed.creditsMicro / MICRO_CREDITS_PER_CREDIT, 2);
  const devicesText = useCountUp(displayed.activeDevices, 0);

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
    <details className="dock-readout">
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
            onClick={refresh}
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
              {requestsText}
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
              {creditsText}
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
              {devicesText}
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
    </details>
  );
}
