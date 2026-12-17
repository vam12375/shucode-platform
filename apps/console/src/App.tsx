import { lazy, startTransition, Suspense, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Boxes, Building2, ChartColumn, HandCoins, HeartPulse, KeyRound, ScrollText, Settings2, ShieldCheck, Smartphone, UserCog, Users } from "lucide-react";
import "./styles-workbench.css";
import { api, navigate, setApiTeamScope, sharedGet } from "./api.js";
import { AuthProvider } from "./auth.js";
import {
  isTeamManager,
  routeAllowed,
  resolveConsoleSection,
  type ConsoleTeam,
  type ConsoleUser,
  type Membership,
  type SessionData,
} from "./permissions.js";
import { Notice } from "./components/StatusChip.js";
import { DialogHost, ToastHost } from "./components/Feedback.js";
import { ConsoleDock } from "./components/ConsoleDock.js";
import { PolarAuthBrand, PolarAuthFrame } from "./components/PolarAuth.js";
import type { NavGroup } from "./navigation.js";

const InvitePage = lazy(() => import("./pages/Invite.js").then(({ InvitePage }) => ({ default: InvitePage })));
const CatalogPage = lazy(() => import("./pages/Tenant.js").then(({ CatalogPage }) => ({ default: CatalogPage })));
const ProfilePage = lazy(() => import("./pages/Tenant.js").then(({ ProfilePage }) => ({ default: ProfilePage })));
const TenantPage = lazy(() => import("./pages/Tenant.js").then(({ TenantPage }) => ({ default: TenantPage })));
const MfaSettings = lazy(() => import("./components/MfaSettings.js").then(({ MfaSettings }) => ({ default: MfaSettings })));
const ApiKeysPage = lazy(() => import("./pages/ApiKeys.js").then(({ ApiKeysPage }) => ({ default: ApiKeysPage })));
const AuditPage = lazy(() => import("./pages/Audit.js").then(({ AuditPage }) => ({ default: AuditPage })));
const DevicesPage = lazy(() => import("./pages/Devices.js").then(({ DevicesPage }) => ({ default: DevicesPage })));
const ModelStatusPage = lazy(() => import("./pages/ModelStatus.js").then(({ ModelStatusPage }) => ({ default: ModelStatusPage })));
const PaymentsPage = lazy(() => import("./pages/Payments.js").then(({ PaymentsPage }) => ({ default: PaymentsPage })));
const QuotaRequestsPage = lazy(() => import("./pages/QuotaRequests.js").then(({ QuotaRequestsPage }) => ({ default: QuotaRequestsPage })));
const UsagePage = lazy(() => import("./pages/Usage.js").then(({ UsagePage }) => ({ default: UsagePage })));

// 页面隐藏无法阻止下载；独立模块由服务端按 root 会话授权交付。
const RootConsole = lazy(() => import("./RootConsole.js"));

export type AdminUser = ConsoleUser;

function normalizeHash(hash: string, platform: boolean): string {
  const raw = hash.replace(/^#/u, "");
  return raw.startsWith("/") && !["/", "/login"].includes(raw) ? raw : platform ? "/overview" : "/usage";
}

/**
 * 滚动条自动隐现：任何内部滚动容器（主区/侧栏/长表/下拉菜单）滚动时加
 * `.is-scrolling`（Webkit/Firefox 滚动条随之浮现，轨道本身透明），
 * 静止 ~1s 后移除。捕获级监听覆盖所有滚动容器。
 */
const EMPTY_TEAMS: ConsoleTeam[] = [];

function useAutoHideScrollbars(): void {
  useEffect(() => {
    const timers = new WeakMap<Element, number>();
    const onScroll = (event: Event): void => {
      const target = event.target;
      if (!(target instanceof Element)) return;
      if (!target.classList.contains("is-scrolling")) {
        target.classList.add("is-scrolling");
      }
      const pending = timers.get(target);
      if (pending !== undefined) window.clearTimeout(pending);
      timers.set(
        target,
        window.setTimeout(() => target.classList.remove("is-scrolling"), 900),
      );
    };
    document.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => document.removeEventListener("scroll", onScroll, { capture: true });
  }, []);
}

function splitRoute(route: string): [string, string] {
  const [section = "teams", param = ""] = route.replace(/^\//u, "").split("/");
  return [section.split("?")[0], param.split("?")[0]];
}

export function App({ session, onSignedOut }: { session: SessionData; onSignedOut: () => void }) {
  const [user, setUser] = useState<AdminUser>(session.user);
  const [memberships, setMemberships] = useState<Membership[]>([]);
  const [platformTeams, setPlatformTeams] = useState<ConsoleTeam[]>([]);
  const [teamId, setTeamId] = useState<string | null>(null);
  const sessionVersion = useRef(0);
  const [mfaSetupRequired, setMfaSetupRequired] = useState(session.mfaSetupRequired === true);
  const [route, setRoute] = useState(() => normalizeHash(window.location.hash, session.user.platformAccess === true));
  const appRef = useRef<HTMLDivElement>(null);
  useAutoHideScrollbars();
  useEffect(() => {
    // 改成页面滚动后，旧位置会跨页面保留；切换页面或团队时统一回到页首。
    window.scrollTo(0, 0);
  }, [route, teamId]);

  const platformController = useRef<AbortController | null>(null);
  const loadPlatformTeams = useCallback(async (version: number) => {
    const signal = platformController.current?.signal;
    if (!signal) return;
    const result = await sharedGet<{ teams: ConsoleTeam[] }>("/teams", { signal });
    if (!signal.aborted && version === sessionVersion.current) setPlatformTeams(result.teams);
  }, []);
  const mountPlatform = useCallback(() => {
    // 管理模块是懒加载的。提前取团队可能在页面挂载前就已完成，导致首屏再取一次。
    const controller = new AbortController();
    platformController.current = controller;
    const version = sessionVersion.current;
    void loadPlatformTeams(version).catch(() => {
      if (!controller.signal.aborted && version === sessionVersion.current) onSignedOut();
    });
    return () => {
      platformController.current = null;
      controller.abort();
    };
  }, [loadPlatformTeams, onSignedOut]);
  const receiveSession = useCallback(async (data: SessionData, version: number) => {
    if (version !== sessionVersion.current) return;
    // 其他标签页切换账号后，重新挂载整个工作台，避免沿用上一用户的面板和在途请求。
    if (data.user.id !== session.user.id) {
      onSignedOut();
      return;
    }
    const active = (data.memberships ?? []).filter(
      (item) => !item.memberDisabledAt && !item.team.disabledAt,
    );
    const saved = localStorage.getItem(`console-team:${data.user.id}`) ?? "";
    const next =
      data.user.platformAccess === true
        ? saved
        : active.some((item) => item.team.id === saved)
          ? saved
          : (active[0]?.team.id ?? "");
    setMemberships(active);
    setTeamId(next);
    setApiTeamScope(next);
    setMfaSetupRequired(data.mfaSetupRequired === true);
    setUser(data.user);
    if (data.user.platformAccess === true && !data.mfaSetupRequired) {
      await loadPlatformTeams(version);
    } else {
      setPlatformTeams([]);
    }
  }, [session.user.id, onSignedOut, loadPlatformTeams]);
  const refreshSession = useCallback(async () => {
    const version = ++sessionVersion.current;
    await receiveSession(await sharedGet<SessionData>("/auth/me"), version);
  }, [receiveSession]);
  useEffect(() => {
    // Entry 已核验会话。首次挂载只应用该结果，保留变更后和定时的主动核验。
    const version = ++sessionVersion.current;
    void receiveSession(session, version).catch(() => {
      if (version === sessionVersion.current) onSignedOut();
    });
    return () => { sessionVersion.current += 1; };
  }, [receiveSession, session, onSignedOut]);

  useEffect(() => {
    // 切页等待异步分块时保留已显示的导航。切换团队与权限变更仍同步生效。
    const onHashChange = () => startTransition(() => {
      setRoute(normalizeHash(window.location.hash, user.platformAccess === true));
    });
    window.addEventListener("hashchange", onHashChange);
    return () => window.removeEventListener("hashchange", onHashChange);
  }, [user.platformAccess]);

  useEffect(() => {
    if (teamId === null || mfaSetupRequired) return;
    // 通过 ref 直接挂 .ready 类，避免挂载首帧 setReady(true) 触发整棵控制台树全量二次重渲染。
    const raf = requestAnimationFrame(() => appRef.current?.classList.add("ready"));
    return () => cancelAnimationFrame(raf);
  }, [teamId !== null, mfaSetupRequired]);

  const logout = useCallback(async () => {
    sessionVersion.current += 1;
    setTeamId(null);
    await api("/auth/logout", { method: "POST" }).catch(() => {});
    setApiTeamScope("");
    setMemberships([]);
    setPlatformTeams([]);
    setMfaSetupRequired(false);
    onSignedOut();
    navigate("/login");
  }, [onSignedOut]);

  const canManagePlatform = user.platformAccess === true;
  const teams = useMemo(
    () => (canManagePlatform ? platformTeams : memberships.map((item) => item.team)),
    [canManagePlatform, platformTeams, memberships],
  );
  const activeTeamId = teamId ?? "";
  const membership = useMemo(
    () => memberships.find((item) => item.team.id === activeTeamId),
    [memberships, activeTeamId],
  );
  const team = useMemo(
    () => teams.find((item) => item.id === activeTeamId),
    [teams, activeTeamId],
  );
  const canManageTeam = isTeamManager(user, membership);
  const selectTeam = useCallback((id: string) => {
    localStorage.setItem(`console-team:${user.id}`, id);
    setApiTeamScope(id);
    setTeamId(id);
  }, [user.id]);
  const noopSelectTeam = useCallback(() => undefined, []);
  const handleSignOut = useCallback(() => { void logout(); }, [logout]);
  const navGroups = useMemo<NavGroup[]>(() => [
    {
      label: canManageTeam ? "团队工作台" : "我的空间",
      items: [
        ...(canManageTeam
          ? [
              { path: "/team", label: "团队概览", icon: Building2 },
              { path: "/members", label: "成员管理", icon: Users },
              { path: "/policy", label: "预算与限制", icon: ShieldCheck },
              { path: "/quota-requests", label: "额度申请", icon: HandCoins },
              { path: "/audit", label: "团队审计", icon: ScrollText },
              { path: "/team-settings", label: "团队设置", icon: Settings2 },
            ]
          : []),
        {
          path: "/usage",
          label: canManageTeam ? "用量与消费" : "我的用量",
          icon: ChartColumn,
        },
        { path: "/catalog", label: "可用模型", icon: Boxes },
        { path: "/model-status", label: "模型状态", icon: HeartPulse },
        { path: "/api-keys", label: "API 密钥", icon: KeyRound },
        { path: "/payments", label: "充值与余额", icon: HandCoins },
        { path: "/devices", label: "本人设备", icon: Smartphone },
        { path: "/profile", label: "个人设置", icon: UserCog },
      ],
    },
  ], [canManageTeam]);
  const mfaAuthValue = useMemo(() => ({
    user,
    memberships,
    teams: EMPTY_TEAMS,
    teamId: "",
    team: undefined,
    membership: undefined,
    canManagePlatform: true,
    canManageTeam: true,
    selectTeam: noopSelectTeam,
    refreshSession,
  }), [user, memberships, noopSelectTeam, refreshSession]);
  const authValue = useMemo(() => ({
    user,
    memberships,
    teams,
    teamId: activeTeamId,
    team,
    membership,
    canManagePlatform,
    canManageTeam,
    selectTeam,
    refreshSession,
  }), [user, memberships, teams, activeTeamId, team, membership, canManagePlatform, canManageTeam, selectTeam, refreshSession]);

  // null 表示尚未应用会话，空字符串则可能是合法的全平台范围。
  if (teamId === null) return <div className="center">加载中…</div>;
  if (mfaSetupRequired) {
    return (
      <AuthProvider value={mfaAuthValue}>
        <ToastHost />
        <DialogHost />
        <PolarAuthFrame>
          <div className="login-card mfa-gate-card">
            <PolarAuthBrand />
            <h1 className="login-title">启用双重验证</h1>
            <p className="login-sub">系统管理员安全绑定</p>
            <p className="readout">
              请先绑定身份验证器，再进入控制台。
            </p>
            <Suspense fallback={<div className="readout">加载中…</div>}>
              <MfaSettings />
            </Suspense>
            <button
              className="btn btn-ghost"
              type="button"
              onClick={handleSignOut}
            >
              退出登录
            </button>
          </div>
        </PolarAuthFrame>
      </AuthProvider>
    );
  }

  const [requestedSection, param] = splitRoute(route);
  const section = resolveConsoleSection(requestedSection, canManagePlatform, canManageTeam);
  const allowed = routeAllowed(section, canManagePlatform, canManageTeam);
  let page: ReactNode;
  switch (section) {
    case "api-keys":
      page = <ApiKeysPage />;
      break;
    case "payments":
      page = <PaymentsPage />;
      break;
    case "team":
    case "members":
    case "policy":
    case "team-settings":
      page = <TenantPage section={section} />;
      break;
    case "quota-requests":
      page = <QuotaRequestsPage />;
      break;
    case "catalog":
      page = <CatalogPage />;
      break;
    case "model-status":
      page = <ModelStatusPage />;
      break;
    case "profile":
      page = <ProfilePage />;
      break;
    case "invite":
      page = <InvitePage onAccepted={refreshSession} user={user} />;
      break;
    case "devices":
      page = <DevicesPage />;
      break;
    case "usage":
      page = <UsagePage />;
      break;
    case "audit":
      page = <AuditPage />;
      break;
    default:
      page = canManagePlatform ? null : <UsagePage />;
  }

  if (
    !canManagePlatform &&
    !teamId &&
    ["team", "usage", "members", "policy", "team-settings", "audit"].includes(section)
  )
    page = (
      <Notice k="尚未加入团队">
        请联系团队管理员获取邀请链接。你可以先管理本人设备和个人资料。
      </Notice>
    );
  if (!allowed)
    page = (
      <Notice tone="stop" k="无权访问">
        此页面需要相应管理权限。<a href="#/usage">返回我的用量</a>
      </Notice>
    );
  // 团队工作台的 4 个子页面共用 TenantPage 实例，避免切页时全量卸载重发 5 个接口。
  const wrapKeySection = ["team", "members", "policy", "team-settings"].includes(section) ? "tenant" : section;
  const renderShell = (groups: NavGroup[], content: ReactNode, referenceNav: ReactNode = null) => (
    <AuthProvider value={authValue}>
      <div className="app" ref={appRef}>
        <ToastHost />
        <DialogHost />
        <a className="skip-link" href="#console-main" onClick={(event) => { event.preventDefault(); document.getElementById("console-main")?.focus(); }}>跳到页面内容</a>
        <ConsoleDock groups={groups} section={section} referenceNav={referenceNav} onSignOut={handleSignOut} />
        <main className="main" id="console-main" tabIndex={-1}>
          <div className="wrap" key={`${user.id}:${teamId}:${canManageTeam}:${wrapKeySection}`}>
            {content}
          </div>
        </main>
      </div>
    </AuthProvider>
  );
  // 首屏让读数条、团队选择器和当前页一起挂载，否则分块下载期间共享的请求可能已结束。
  return (
    <Suspense fallback={<div className="center">加载中…</div>}>
      {canManagePlatform ? (
        <RootConsole section={section} param={param} userId={user.id} page={page} onMount={mountPlatform}>
          {renderShell}
        </RootConsole>
      ) : renderShell(navGroups, page)}
    </Suspense>
  );
}
