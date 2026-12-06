/**
 * 模型状态页的类型与纯函数（便于脱离 React 单测）。
 *
 * 口径：状态（operational/degraded/down/unknown）完全由服务端按 thresholds 判定，
 * 这里只负责展示映射、筛选与格式化，不重新计算成功率或状态。
 * 时间：API 返回 UTC ISO，展示一律用访问者本机时区（与其它页面固定上海墙钟不同，
 * 这是本页的契约约定）；格式化函数接受可选 timeZone，仅为让测试不依赖运行环境时区。
 */

export type ModelStatusWindow = "1h" | "6h" | "24h" | "7d";
export type ModelStatusValue = "operational" | "degraded" | "down" | "unknown";
export type ModelStatusFilter = "all" | ModelStatusValue;
/** 与 StatusChip 的 ChipTone 子集同值，避免纯函数模块依赖 React 组件文件。 */
export type ModelStatusTone = "ok" | "hot" | "stop" | "mute";

export interface ModelStatusBucket {
  start: string;
  status: ModelStatusValue;
  requests: number;
  errors: number;
  successRate: number | null;
  p50LatencyMs: number | null;
}

export interface ModelStatusProvider {
  providerId: string;
  providerName: string;
  status: ModelStatusValue;
  successRate: number | null;
  requests: number;
  errors: number;
  p50LatencyMs: number | null;
  buckets: ModelStatusBucket[];
}

export interface ModelStatusModel {
  modelId: string;
  displayName?: string;
  status: ModelStatusValue;
  successRate: number | null;
  requests: number;
  errors: number;
  p50LatencyMs: number | null;
  p95LatencyMs: number | null;
  buckets: ModelStatusBucket[];
  /** 仅平台管理员的响应才会出现；普通用户响应里没有该键。 */
  providers?: ModelStatusProvider[];
}

export interface ModelStatusResponse {
  window: ModelStatusWindow;
  bucketMinutes: number;
  generatedAt: string;
  since: string;
  until: string;
  thresholds: { operational: number; degraded: number; minSamples: number };
  models: ModelStatusModel[];
}

export const MODEL_STATUS_WINDOWS: { value: ModelStatusWindow; label: string }[] = [
  { value: "1h", label: "1 小时" },
  { value: "6h", label: "6 小时" },
  { value: "24h", label: "24 小时" },
  { value: "7d", label: "7 天" },
];

export const DEFAULT_MODEL_STATUS_WINDOW: ModelStatusWindow = "24h";
/** 自动刷新间隔；服务端有约 30 秒缓存，60 秒不会白刷。 */
export const MODEL_STATUS_REFRESH_MS = 60_000;

const STATUS_ORDER: ModelStatusValue[] = ["operational", "degraded", "down", "unknown"];

const STATUS_LABEL: Record<ModelStatusValue, string> = {
  operational: "正常",
  degraded: "降级",
  down: "异常",
  unknown: "无数据",
};

const STATUS_TONE: Record<ModelStatusValue, ModelStatusTone> = {
  operational: "ok",
  degraded: "hot",
  down: "stop",
  unknown: "mute",
};

/** 排序权重：异常最前、降级次之、正常随后、无数据垫底，让需要关注的模型先露出。 */
const SEVERITY_RANK: Record<ModelStatusValue, number> = {
  down: 0,
  degraded: 1,
  operational: 2,
  unknown: 3,
};

export const MODEL_STATUS_FILTERS: { value: ModelStatusFilter; label: string }[] = [
  { value: "all", label: "全部状态" },
  ...STATUS_ORDER.map((value) => ({ value, label: STATUS_LABEL[value] })),
];

export function statusLabel(status: ModelStatusValue): string {
  return STATUS_LABEL[status] ?? STATUS_LABEL.unknown;
}

/** 状态 → Chip tone（形状 + 颜色 + 文字三重编码，沿用 design.md §9 五级语义）。 */
export function statusTone(status: ModelStatusValue): ModelStatusTone {
  return STATUS_TONE[status] ?? "mute";
}

/** 时间条单格的 CSS 修饰类；未知状态一律落到中性色。 */
export function bucketClassName(status: ModelStatusValue): string {
  return `ms-cell ${statusTone(status)}`;
}

export function isModelStatusWindow(value: string): value is ModelStatusWindow {
  return MODEL_STATUS_WINDOWS.some((item) => item.value === value);
}

export function windowLabel(window: ModelStatusWindow): string {
  return MODEL_STATUS_WINDOWS.find((item) => item.value === window)?.label ?? window;
}

/** 成功率读数：0-100 → "99.2%"，整数不带小数；null → "—"。 */
export function formatSuccessRate(rate: number | null | undefined): string {
  if (rate === null || rate === undefined || !Number.isFinite(rate)) return "—";
  const rounded = Math.round(rate * 10) / 10;
  return `${Number.isInteger(rounded) ? rounded.toFixed(0) : rounded.toFixed(1)}%`;
}

/** 延迟读数：<1000ms 用毫秒，否则用秒（两位小数）；null → "—"。 */
export function formatLatency(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return "—";
  if (ms < 1000) return `${Math.round(ms)} ms`;
  return `${(ms / 1000).toFixed(2)} s`;
}

export function formatRequests(count: number): string {
  return count.toLocaleString("en-US");
}

function parts(date: Date, timeZone: string | undefined): Record<string, string> {
  const formatter = new Intl.DateTimeFormat("en-GB", {
    timeZone,
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
  });
  const out: Record<string, string> = {};
  for (const part of formatter.formatToParts(date)) out[part.type] = part.value;
  return out;
}

/** "HH:mm"（本机时区）；非法时间原样返回。 */
export function formatClock(iso: string, timeZone?: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  const p = parts(date, timeZone);
  return `${p.hour}:${p.minute}`;
}

/** "HH:mm:ss"（本机时区），用于「最近更新」。 */
export function formatClockSeconds(iso: string, timeZone?: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  const p = parts(date, timeZone);
  return `${p.hour}:${p.minute}:${p.second}`;
}

/** "MM-DD HH:mm"（本机时区）。 */
export function formatDateClock(iso: string, timeZone?: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  const p = parts(date, timeZone);
  return `${p.month}-${p.day} ${p.hour}:${p.minute}`;
}

/** 桶时间范围："MM-DD HH:mm – HH:mm"；跨日时结束端带日期。 */
export function formatBucketRange(startIso: string, bucketMinutes: number, timeZone?: string): string {
  const start = new Date(startIso);
  if (Number.isNaN(start.getTime())) return startIso;
  const end = new Date(start.getTime() + bucketMinutes * 60_000);
  const startText = formatDateClock(start.toISOString(), timeZone);
  const sameDay = startText.slice(0, 5) === formatDateClock(end.toISOString(), timeZone).slice(0, 5);
  const endText = sameDay ? formatClock(end.toISOString(), timeZone) : formatDateClock(end.toISOString(), timeZone);
  return `${startText} – ${endText}`;
}

/**
 * 时间条单格悬浮提示（多行，CSS 用 white-space: pre-line 展示，同时也是 title 兜底）。
 * 有请求但样本不足时服务端给 unknown；这里只改文案为「样本不足」，不在前端重新判定状态，
 * 否则「状态：无数据 / 请求数：2（失败 2）」自相矛盾，还会把低流量模型的失败吞成灰格。
 */
export function bucketTooltip(
  bucket: ModelStatusBucket,
  bucketMinutes: number,
  timeZone?: string,
  minSamples?: number,
): string {
  const lines = [formatBucketRange(bucket.start, bucketMinutes, timeZone)];
  if (bucket.requests <= 0) {
    lines.push("无请求");
    return lines.join("\n");
  }
  if (bucket.status === "unknown") {
    lines.push(minSamples ? `状态：样本不足（少于 ${minSamples} 次）` : "状态：样本不足");
  } else {
    lines.push(`状态：${statusLabel(bucket.status)}`);
  }
  lines.push(`请求数：${formatRequests(bucket.requests)}（失败 ${formatRequests(bucket.errors)}）`);
  lines.push(`成功率：${formatSuccessRate(bucket.successRate)}`);
  lines.push(`P50：${formatLatency(bucket.p50LatencyMs)}`);
  return lines.join("\n");
}

/** 时间条的屏幕阅读器摘要：各状态格数 + 覆盖范围。 */
export function timelineSummary(buckets: ModelStatusBucket[], windowLabelText: string): string {
  if (buckets.length === 0) return `${windowLabelText}内暂无时间条数据`;
  const counts = countByStatus(buckets);
  const segments = STATUS_ORDER.filter((status) => counts[status] > 0).map(
    (status) => `${statusLabel(status)} ${counts[status]} 格`,
  );
  return `${windowLabelText}时间条，共 ${buckets.length} 格：${segments.join("，")}`;
}

export function countByStatus<T extends { status: ModelStatusValue }>(items: T[]): Record<ModelStatusValue, number> {
  const counts: Record<ModelStatusValue, number> = { operational: 0, degraded: 0, down: 0, unknown: 0 };
  for (const item of items) counts[item.status in counts ? item.status : "unknown"] += 1;
  return counts;
}

/** 顶部汇总读数：直接采用服务端给出的每模型状态计数。 */
export function summarizeModels(models: ModelStatusModel[]): Record<ModelStatusValue, number> {
  return countByStatus(models);
}

/** 按名称（显示名或模型 ID，忽略大小写与首尾空白）与状态筛选；保持输入顺序。 */
export function filterModels(
  models: ModelStatusModel[],
  query: string,
  status: ModelStatusFilter,
): ModelStatusModel[] {
  const needle = query.trim().toLocaleLowerCase();
  return models.filter((model) => {
    if (status !== "all" && model.status !== status) return false;
    if (!needle) return true;
    return `${model.displayName ?? ""} ${model.modelId}`.toLocaleLowerCase().includes(needle);
  });
}

/** 稳定排序：严重程度优先，同级保持服务端给出的目录顺序。返回新数组。 */
export function sortBySeverity(models: ModelStatusModel[]): ModelStatusModel[] {
  return models
    .map((model, index) => ({ model, index }))
    .sort(
      (a, b) =>
        (SEVERITY_RANK[a.model.status] ?? 3) - (SEVERITY_RANK[b.model.status] ?? 3) || a.index - b.index,
    )
    .map((entry) => entry.model);
}

export function modelTitle(model: Pick<ModelStatusModel, "modelId" | "displayName">): string {
  return model.displayName?.trim() ? model.displayName : model.modelId;
}

/** 时间条首尾标注：起点用「MM-DD HH:mm」，终点固定「现在」。 */
export function timelineEdgeLabels(
  buckets: ModelStatusBucket[],
  timeZone?: string,
): { start: string; end: string } | null {
  if (buckets.length === 0) return null;
  return { start: formatDateClock(buckets[0].start, timeZone), end: "现在" };
}
