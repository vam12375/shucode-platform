import { lazy, useEffect, type ReactNode } from "react";
import { Activity, BookOpen, Boxes, ChartColumn, Clapperboard, HandCoins, HeartPulse, KeyRound, LayoutDashboard, LayoutGrid, LayoutTemplate, ContactRound, PackageCheck, Palette, Plug, ScrollText, SlidersHorizontal, Smartphone, Tags, Users } from "lucide-react";
import { Glyph } from "./components/Icon.js";
import type { NavGroup } from "./navigation.js";

const ApiDocumentationPage = lazy(() => import("./pages/ApiDocs.js").then(({ ApiDocumentationPage }) => ({ default: ApiDocumentationPage })));
const ConfigPage = lazy(() => import("./pages/ConfigPage.js").then(({ ConfigPage }) => ({ default: ConfigPage })));
const ModelsPage = lazy(() => import("./pages/Models.js").then(({ ModelsPage }) => ({ default: ModelsPage })));
const ModelDisplayPage = lazy(() => import("./pages/ModelDisplay.js").then(({ ModelDisplayPage }) => ({ default: ModelDisplayPage })));
const PortraitsPage = lazy(() => import("./pages/Portraits.js"));
const MediaModelsPage = lazy(() => import("./pages/MediaModels.js").then(({ MediaModelsPage }) => ({ default: MediaModelsPage })));
const OpsPage = lazy(() => import("./pages/Ops.js").then(({ OpsPage }) => ({ default: OpsPage })));
const OverviewPage = lazy(() => import("./pages/Overview.js").then(({ OverviewPage }) => ({ default: OverviewPage })));
const OrgPage = lazy(() => import("./pages/Org.js").then(({ OrgPage }) => ({ default: OrgPage })));
const CreditPackagesPage = lazy(() => import("./pages/CreditPackages.js").then(({ CreditPackagesPage }) => ({ default: CreditPackagesPage })));
const PricingPage = lazy(() => import("./pages/Pricing.js").then(({ PricingPage }) => ({ default: PricingPage })));
const ProvidersPage = lazy(() => import("./pages/Providers.js").then(({ ProvidersPage }) => ({ default: ProvidersPage })));
const ReleasesPage = lazy(() => import("./pages/Releases.js").then(({ ReleasesPage }) => ({ default: ReleasesPage })));
const TeamDetailPage = lazy(() => import("./pages/TeamDetail.js").then(({ TeamDetailPage }) => ({ default: TeamDetailPage })));
const TemplateLibraryPage = lazy(() => import("./pages/TemplateLibrary.js").then(({ TemplateLibraryPage }) => ({ default: TemplateLibraryPage })));
const UiLibraryPage = lazy(() => import("./pages/UiLibrary.js").then(({ UiLibraryPage }) => ({ default: UiLibraryPage })));

const NAV_GROUPS = [
  { label: "总览", items: [{ path: "/overview", label: "总览", icon: LayoutDashboard }] },
  {
    label: "组织",
    items: [
      { path: "/org", label: "团队与账号", icon: Users },
      { path: "/audit", label: "审计日志", icon: ScrollText },
      { path: "/quota-requests", label: "额度申请审批", icon: HandCoins },
    ],
  },
  {
    label: "计量",
    items: [
      { path: "/usage", label: "用量", icon: ChartColumn },
      { path: "/payments", label: "充值与余额", icon: HandCoins },
      { path: "/credit-packages", label: "充值套餐", icon: PackageCheck },
      { path: "/ops", label: "运维大盘", icon: Activity },
      { path: "/model-status", label: "模型状态", icon: HeartPulse },
    ],
  },
  {
    label: "下发",
    items: [
      { path: "/releases", label: "内置配置发布", icon: PackageCheck },
      { path: "/models", label: "模型目录", icon: Boxes },
      { path: "/pricing", label: "模型定价库", icon: Tags },
      { path: "/config", label: "平台配置", icon: SlidersHorizontal },
    ],
  },
  {
    label: "接入",
    items: [
      { path: "/providers", label: "上游供应商", icon: Plug },
      { path: "/media-models", label: "媒体模型", icon: Clapperboard },
      { path: "/portraits", label: "虚拟人像库", icon: ContactRound },
      { path: "/model-display", label: "模型展示", icon: LayoutGrid },
      { path: "/devices", label: "设备凭据", icon: Smartphone },
      { path: "/api-keys", label: "API 密钥", icon: KeyRound },
      { path: "/api-docs", label: "接口文档", icon: BookOpen },
    ],
  },
] satisfies NavGroup[];


export default function RootConsole({ section, param, userId, page, onMount, children }: {
  section: string;
  param: string;
  userId: string;
  page: ReactNode;
  onMount: () => () => void;
  children: (groups: NavGroup[], page: ReactNode, referenceNav: ReactNode) => ReactNode;
}) {
  useEffect(onMount, [onMount]);
  switch (section) {
    case "overview": page = <OverviewPage />; break;
    case "credit-packages": page = <CreditPackagesPage />; break;
    case "releases": page = <ReleasesPage />; break;
    case "models": page = <ModelsPage />; break;
    case "model-display": page = <ModelDisplayPage />; break;
    case "portraits": page = <PortraitsPage />; break;
    case "media-models": page = <MediaModelsPage />; break;
    case "pricing": page = <PricingPage />; break;
    case "providers": page = <ProvidersPage />; break;
    case "config": page = <ConfigPage />; break;
    case "ops": page = <OpsPage />; break;
    case "template-library": page = <TemplateLibraryPage />; break;
    case "ui": page = <UiLibraryPage />; break;
    case "api-docs": page = <ApiDocumentationPage endpointId={param} />; break;
    case "org":
    case "users": page = <OrgPage currentUserId={userId} />; break;
    case "teams": page = param ? <TeamDetailPage teamId={param} /> : <OrgPage currentUserId={userId} />; break;
    default: page ??= <OverviewPage />;
  }
  return children(NAV_GROUPS, page, (
    <div className="side-ref">
      <p className="nav-group">参考</p>
      <a href="#/ui" className={section === "ui" ? "nav-item active" : "nav-item"}>
        <Glyph icon={Palette} /><span>UI 组件库</span>
      </a>
      <a href="#/template-library" className={section === "template-library" ? "nav-item active" : "nav-item"}>
        <Glyph icon={LayoutTemplate} /><span>模板库</span>
      </a>
    </div>
  ));
}
