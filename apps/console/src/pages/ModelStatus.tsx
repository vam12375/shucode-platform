import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ChevronDown, HeartPulse, RefreshCw, Search } from "lucide-react";
import { api } from "../api.js";
import { useAuth } from "../auth.js";
import { Glyph, PageTitle } from "../components/Icon.js";
import { Select } from "../components/Select.js";
import { Chip, Notice } from "../components/StatusChip.js";
import {
  DEFAULT_MODEL_STATUS_WINDOW,
  MODEL_STATUS_FILTERS,
  MODEL_STATUS_REFRESH_MS,
  MODEL_STATUS_WINDOWS,
  bucketClassName,
  bucketTooltip,
  filterModels,
  formatClockSeconds,
  formatLatency,
  formatRequests,
  formatSuccessRate,
  modelTitle,
  sortBySeverity,
  statusLabel,
  statusTone,
  summarizeModels,
  timelineEdgeLabels,
  timelineSummary,
  windowLabel,
  type ModelStatusBucket,
  type ModelStatusFilter,
  type ModelStatusModel,
  type ModelStatusProvider,
  type ModelStatusResponse,
  type ModelStatusValue,
  type ModelStatusWindow,
} from "../model-status.js";
import "./model-status.css";

const SUMMARY_ITEMS: { status: ModelStatusValue; label: string }[] = [
  { status: "operational", label: "正常" },
  { status: "degraded", label: "降级" },
  { status: "down", label: "异常" },
  { status: "unknown", label: "无数据" },
];

/** 时间条：每桶一格，颜色按服务端给出的 status；悬浮提示含时间、请求数、成功率、P50。 */
function Timeline({
  buckets,
  bucketMinutes,
  label,
  windowText,
  minSamples,
}: {
  buckets: ModelStatusBucket[];
  bucketMinutes: number;
  label: string;
  windowText: string;
  minSamples: number;
}) {
  const edges = timelineEdgeLabels(buckets);
  const last = buckets.length - 1;
  return (
    <div className="ms-timeline">
      <div
        className="ms-bar"
        role="group"
        aria-label={`${label}：${timelineSummary(buckets, windowText)}`}
        style={{ gridTemplateColumns: `repeat(${Math.max(buckets.length, 1)}, minmax(0, 1fr))` }}
      >
        {buckets.map((bucket, index) => {
          const tip = bucketTooltip(bucket, bucketMinutes, undefined, minSamples);
          // 两端的提示框向内收，避免被卡片边缘裁掉。
          const edge = index < 3 ? " edge-start" : index > last - 3 ? " edge-end" : "";
          // 格子可聚焦：键盘与读屏用户靠 aria-label 读到每桶读数；不再设原生 title，避免与自定义提示叠成两层。
          return (
            <span
              key={bucket.start}
              role="img"
              tabIndex={0}
              className={`${bucketClassName(bucket.status)}${edge}`}
              data-tip={tip}
              aria-label={tip.replace(/\n/gu, "，")}
            />
          );
        })}
      </div>
      {edges ? (
        <div className="ms-axis" aria-hidden="true">
          <span>{edges.start}</span>
          <span>{edges.end}</span>
        </div>
      ) : null}
    </div>
  );
}

function Stats({
  successRate,
  p50LatencyMs,
  requests,
  errors,
}: {
  successRate: number | null;
  p50LatencyMs: number | null;
  requests: number;
  errors: number;
}) {
  return (
    <dl className="ms-stats">
      <div>
        <dt>成功率</dt>
        <dd>{formatSuccessRate(successRate)}</dd>
      </div>
      <div>
        <dt>P50 延迟</dt>
        <dd>{formatLatency(p50LatencyMs)}</dd>
      </div>
      <div>
        <dt>请求数</dt>
        <dd>
          {formatRequests(requests)}
          {errors > 0 ? <small>失败 {formatRequests(errors)}</small> : null}
        </dd>
      </div>
    </dl>
  );
}

function ProviderRow({
  provider,
  bucketMinutes,
  windowText,
  minSamples,
}: {
  provider: ModelStatusProvider;
  bucketMinutes: number;
  windowText: string;
  minSamples: number;
}) {
  return (
    <li className="ms-provider">
      <div className="ms-provider-head">
        <b>{provider.providerName}</b>
        <Chip tone={statusTone(provider.status)}>{statusLabel(provider.status)}</Chip>
      </div>
      <Stats
        successRate={provider.successRate}
        p50LatencyMs={provider.p50LatencyMs}
        requests={provider.requests}
        errors={provider.errors}
      />
      <Timeline
        buckets={provider.buckets}
        bucketMinutes={bucketMinutes}
        label={`${provider.providerName} 渠道`}
        windowText={windowText}
        minSamples={minSamples}
      />
    </li>
  );
}

function ModelCard({
  model,
  bucketMinutes,
  windowText,
  minSamples,
  showProviders,
  expanded,
  onToggle,
}: {
  model: ModelStatusModel;
  bucketMinutes: number;
  windowText: string;
  minSamples: number;
  showProviders: boolean;
  expanded: boolean;
  onToggle: () => void;
}) {
  const title = modelTitle(model);
  // 渠道概念只对平台管理员出现；普通用户即使响应里带了该键也不渲染。
  const providers = showProviders ? (model.providers ?? []) : [];
  const providersId = `ms-providers-${model.modelId.replace(/[^a-zA-Z0-9_-]/gu, "_")}`;
  return (
    <li className={`ms-card ${statusTone(model.status)}`}>
      <div className="ms-card-head">
        <div className="ms-name">
          <b>{title}</b>
          {title !== model.modelId ? <span className="readout">{model.modelId}</span> : null}
        </div>
        <Chip tone={statusTone(model.status)}>{statusLabel(model.status)}</Chip>
      </div>
      <Stats
        successRate={model.successRate}
        p50LatencyMs={model.p50LatencyMs}
        requests={model.requests}
        errors={model.errors}
      />
      <Timeline
        buckets={model.buckets}
        bucketMinutes={bucketMinutes}
        label={title}
        windowText={windowText}
        minSamples={minSamples}
      />
      {providers.length > 0 ? (
        <>
          <button
            type="button"
            className="ms-expand"
            aria-expanded={expanded}
            aria-controls={providersId}
            onClick={onToggle}
          >
            <Glyph icon={ChevronDown} size={14} strokeWidth={2} />
            按渠道展开（{providers.length}）
          </button>
          {expanded ? (
            <ul className="ms-providers" id={providersId} aria-label={`${title} 的渠道状态`}>
              {providers.map((provider) => (
                <ProviderRow
                  key={provider.providerId}
                  provider={provider}
                  bucketMinutes={bucketMinutes}
                  windowText={windowText}
                  minSamples={minSamples}
                />
              ))}
            </ul>
          ) : null}
        </>
      ) : null}
    </li>
  );
}

export function ModelStatusPage() {
  const { canManagePlatform, canManageTeam } = useAuth();
  const usageScope = canManagePlatform ? "全平台请求" : canManageTeam ? "当前团队请求" : "我的请求";
  const [windowKey, setWindowKey] = useState<ModelStatusWindow>(DEFAULT_MODEL_STATUS_WINDOW);
  const [data, setData] = useState<ModelStatusResponse | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [query, setQuery] = useState("");
  const [statusFilter, setStatusFilter] = useState<ModelStatusFilter>("all");
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set());
  const requestVersion = useRef(0);
  const lastLoadedAt = useRef(0);

  const load = useCallback(async () => {
    const version = ++requestVersion.current;
    setLoading(true);
    try {
      const result = await api<ModelStatusResponse>(`/model-status?window=${windowKey}`);
      // 切换窗口后旧请求仍可能返回；只接受最后一次请求的结果。
      if (version !== requestVersion.current) return;
      setData(result);
      setError("");
      lastLoadedAt.current = Date.now();
    } catch (loadError) {
      if (version === requestVersion.current) {
        setError(loadError instanceof Error ? loadError.message : "加载失败");
      }
    } finally {
      if (version === requestVersion.current) setLoading(false);
    }
  }, [windowKey]);

  useEffect(() => {
    // 窗口变化时清掉旧数据，避免用旧桶宽渲染新窗口。
    setData(null);
    void load();
    const timer = window.setInterval(() => {
      if (!document.hidden) void load();
    }, MODEL_STATUS_REFRESH_MS);
    // 页面重新可见时若数据已过期，立即补一次，而不是等下个整分钟。
    const onVisible = () => {
      if (!document.hidden && Date.now() - lastLoadedAt.current >= MODEL_STATUS_REFRESH_MS) void load();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      requestVersion.current += 1;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [load]);

  const models = useMemo(() => sortBySeverity(data?.models ?? []), [data]);
  const visible = useMemo(() => filterModels(models, query, statusFilter), [models, query, statusFilter]);
  const summary = useMemo(() => summarizeModels(models), [models]);
  const windowText = windowLabel(windowKey);
  const hasProviders = canManagePlatform && models.some((model) => (model.providers?.length ?? 0) > 0);
  const allExpanded =
    hasProviders &&
    models.filter((model) => (model.providers?.length ?? 0) > 0).every((model) => expanded.has(model.modelId));

  const toggleOne = (modelId: string) =>
    setExpanded((previous) => {
      const next = new Set(previous);
      if (next.has(modelId)) next.delete(modelId);
      else next.add(modelId);
      return next;
    });
  const toggleAll = () =>
    setExpanded(
      allExpanded
        ? new Set()
        : new Set(models.filter((model) => (model.providers?.length ?? 0) > 0).map((model) => model.modelId)),
    );

  const filtering = query.trim() !== "" || statusFilter !== "all";

  return (
    <div className="polar-metrics ms-page">
      <header className="page-head">
        <div>
          <p className="eyebrow">Model status · {windowText}</p>
          <PageTitle icon={HeartPulse}>模型状态</PageTitle>
          <p className="page-sub">{usageScope}的成功率与延迟 · 每 60 秒自动刷新</p>
        </div>
        <div className="ms-head-actions">
          <span className="readout" aria-live="polite">
            {data ? `最近更新 ${formatClockSeconds(data.generatedAt)}` : "尚未更新"}
          </span>
          <button className="btn btn-ghost" type="button" disabled={loading} onClick={() => void load()}>
            <Glyph icon={RefreshCw} size={14} strokeWidth={2} />
            {loading ? "更新中…" : "刷新"}
          </button>
        </div>
      </header>

      {error ? (
        <Notice tone="stop" k="加载失败">
          {error}
          <button className="btn btn-ghost btn-sm" type="button" onClick={() => void load()}>
            重试
          </button>
        </Notice>
      ) : null}

      <section className="ms-summary" aria-label="模型状态汇总">
        {SUMMARY_ITEMS.map((item) => (
          <div key={item.status} className={`ms-summary-cell ${statusTone(item.status)}`}>
            <span className="ms-summary-label">{item.label}</span>
            <b>{data ? summary[item.status] : "—"}</b>
            <span className="ms-summary-unit">个模型</span>
          </div>
        ))}
      </section>

      <section className="ms-toolbar" aria-label="筛选与窗口">
        <div className="polar-segmented" role="group" aria-label="统计窗口">
          {MODEL_STATUS_WINDOWS.map((item) => (
            <button
              key={item.value}
              type="button"
              aria-pressed={windowKey === item.value}
              onClick={() => setWindowKey(item.value)}
            >
              {item.label}
            </button>
          ))}
        </div>
        <label className="ms-search">
          <Glyph icon={Search} size={14} strokeWidth={2} />
          <input
            className="input"
            type="search"
            value={query}
            placeholder="按名称搜索模型"
            aria-label="按名称搜索模型"
            onChange={(event) => setQuery(event.target.value)}
          />
        </label>
        <Select
          ariaLabel="按状态筛选"
          style={{ width: 140 }}
          value={statusFilter}
          onChange={(value) => setStatusFilter(value as ModelStatusFilter)}
          options={MODEL_STATUS_FILTERS}
        />
        {hasProviders ? (
          <button className="btn btn-ghost" type="button" aria-pressed={allExpanded} onClick={toggleAll}>
            {allExpanded ? "收起全部渠道" : "展开全部渠道"}
          </button>
        ) : null}
        <ul className="ms-legend" aria-label="图例">
          {SUMMARY_ITEMS.map((item) => (
            <li key={item.status}>
              <i className={`ms-swatch ${statusTone(item.status)}`} aria-hidden="true" />
              {item.label}
            </li>
          ))}
        </ul>
      </section>

      {data === null && loading ? (
        <p className="polar-chart-empty" role="status">
          正在加载模型状态…
        </p>
      ) : null}

      {data !== null && models.length === 0 ? (
        <div className="empty">
          <h2>暂无可见模型</h2>
          <p>当前没有可展示的模型。模型上架后，这里会按真实请求显示它们的状态。</p>
        </div>
      ) : null}

      {data !== null && models.length > 0 && visible.length === 0 ? (
        <div className="empty">
          <h2>没有匹配的模型</h2>
          <p>{filtering ? "换一个关键词或状态条件试试。" : "暂无数据。"}</p>
          {filtering ? (
            <button
              className="btn btn-ghost"
              type="button"
              onClick={() => {
                setQuery("");
                setStatusFilter("all");
              }}
            >
              清除筛选
            </button>
          ) : null}
        </div>
      ) : null}

      {data !== null && visible.length > 0 ? (
        <ul className="ms-grid" aria-label={`模型状态列表，${windowText}，共 ${visible.length} 个`}>
          {visible.map((model) => (
            <ModelCard
              key={model.modelId}
              model={model}
              bucketMinutes={data.bucketMinutes}
              windowText={windowText}
              minSamples={data.thresholds.minSamples}
              showProviders={canManagePlatform}
              expanded={expanded.has(model.modelId)}
              onToggle={() => toggleOne(model.modelId)}
            />
          ))}
        </ul>
      ) : null}

      {data ? (
        <p className="ms-foot">
          状态按每个时段的成功率判定：不低于 {data.thresholds.operational}% 为正常，不低于 {data.thresholds.degraded}%
          为降级，其余为异常；样本少于 {data.thresholds.minSamples} 次视为无数据。已中止的请求，以及由请求参数或内容引起的失败
          （如参数错误、空结果、调用方取消的后台任务）不计入成功率，所以这里的失败数可能少于「用量」里的失败记录。窗口级 P50 为各时段读数的加权近似。
          {canManagePlatform ? "渠道统计按请求最终归属的渠道计算。" : null}
        </p>
      ) : null}
    </div>
  );
}
