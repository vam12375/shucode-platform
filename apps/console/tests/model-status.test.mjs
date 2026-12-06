import assert from "node:assert/strict";
import test from "node:test";
import {
  MODEL_STATUS_FILTERS,
  MODEL_STATUS_WINDOWS,
  bucketClassName,
  bucketTooltip,
  filterModels,
  formatBucketRange,
  formatClock,
  formatClockSeconds,
  formatLatency,
  formatSuccessRate,
  isModelStatusWindow,
  modelTitle,
  sortBySeverity,
  statusLabel,
  statusTone,
  summarizeModels,
  timelineSummary,
} from "../src/model-status.ts";
import { routeAllowed } from "../src/permissions.ts";

const model = (modelId, status, extra = {}) => ({
  modelId,
  status,
  successRate: null,
  requests: 0,
  errors: 0,
  p50LatencyMs: null,
  p95LatencyMs: null,
  buckets: [],
  ...extra,
});

test("status maps to the five-tone semantics and neutral fallback", () => {
  assert.equal(statusTone("operational"), "ok");
  assert.equal(statusTone("degraded"), "hot");
  assert.equal(statusTone("down"), "stop");
  assert.equal(statusTone("unknown"), "mute");
  assert.equal(statusTone("something-new"), "mute");
  assert.equal(statusLabel("operational"), "正常");
  assert.equal(statusLabel("degraded"), "降级");
  assert.equal(statusLabel("down"), "异常");
  assert.equal(statusLabel("unknown"), "无数据");
  assert.equal(bucketClassName("down"), "ms-cell stop");
  assert.equal(bucketClassName("unknown"), "ms-cell mute");
});

test("success rate and latency formatting", () => {
  assert.equal(formatSuccessRate(100), "100%");
  assert.equal(formatSuccessRate(99.25), "99.3%");
  assert.equal(formatSuccessRate(80), "80%");
  assert.equal(formatSuccessRate(null), "—");
  assert.equal(formatSuccessRate(undefined), "—");
  assert.equal(formatLatency(850.4), "850 ms");
  assert.equal(formatLatency(1234), "1.23 s");
  assert.equal(formatLatency(null), "—");
});

test("bucket times are rendered in the requested time zone, not hard-coded to Shanghai", () => {
  const iso = "2026-12-06T16:30:00Z";
  assert.equal(formatClock(iso, "UTC"), "16:30");
  assert.equal(formatClock(iso, "Asia/Shanghai"), "00:30");
  assert.equal(formatClockSeconds("2026-12-06T16:30:45Z", "UTC"), "16:30:45");
  assert.equal(formatBucketRange(iso, 60, "UTC"), "12-06 16:30 – 17:30");
  // 跨日：结束端带日期。
  assert.equal(formatBucketRange("2026-12-06T23:30:00Z", 60, "UTC"), "12-06 23:30 – 12-07 00:30");
  assert.equal(formatClock("not-a-date", "UTC"), "not-a-date");
});

test("bucket tooltip shows time, requests, success rate and P50; empty buckets say no requests", () => {
  const tip = bucketTooltip(
    { start: "2026-12-06T10:00:00Z", status: "degraded", requests: 20, errors: 3, successRate: 85, p50LatencyMs: 1500 },
    60,
    "UTC",
  );
  assert.match(tip, /12-06 10:00 – 11:00/u);
  assert.match(tip, /请求数：20（失败 3）/u);
  assert.match(tip, /成功率：85%/u);
  assert.match(tip, /P50：1\.50 s/u);
  const empty = bucketTooltip(
    { start: "2026-12-06T10:00:00Z", status: "unknown", requests: 0, errors: 0, successRate: null, p50LatencyMs: null },
    60,
    "UTC",
  );
  assert.match(empty, /无请求/u);
  assert.doesNotMatch(empty, /成功率/u);
  // 有请求但样本不足：服务端给 unknown，文案不能写成「无数据」而与请求数矛盾。
  const sparse = bucketTooltip(
    { start: "2026-12-06T10:00:00Z", status: "unknown", requests: 2, errors: 2, successRate: 0, p50LatencyMs: null },
    60,
    "UTC",
    3,
  );
  assert.match(sparse, /状态：样本不足（少于 3 次）/u);
  assert.match(sparse, /请求数：2（失败 2）/u);
  assert.doesNotMatch(sparse, /无数据/u);
});

test("filter matches display name or model id case-insensitively and by status", () => {
  const models = [
    model("gpt-5", "operational", { displayName: "门道旗舰" }),
    model("claude-x", "down"),
    model("GPT-mini", "degraded"),
    model("silent", "unknown"),
  ];
  assert.deepEqual(filterModels(models, "", "all").map((m) => m.modelId), ["gpt-5", "claude-x", "GPT-mini", "silent"]);
  assert.deepEqual(filterModels(models, "  GPT ", "all").map((m) => m.modelId), ["gpt-5", "GPT-mini"]);
  assert.deepEqual(filterModels(models, "旗舰", "all").map((m) => m.modelId), ["gpt-5"]);
  assert.deepEqual(filterModels(models, "", "down").map((m) => m.modelId), ["claude-x"]);
  assert.deepEqual(filterModels(models, "gpt", "degraded").map((m) => m.modelId), ["GPT-mini"]);
  assert.deepEqual(filterModels(models, "nope", "all"), []);
});

test("sorting puts problems first, keeps catalog order within a level and does not mutate input", () => {
  const models = [
    model("a", "unknown"),
    model("b", "operational"),
    model("c", "down"),
    model("d", "operational"),
    model("e", "degraded"),
  ];
  const sorted = sortBySeverity(models);
  assert.deepEqual(sorted.map((m) => m.modelId), ["c", "e", "b", "d", "a"]);
  assert.deepEqual(models.map((m) => m.modelId), ["a", "b", "c", "d", "e"]);
});

test("summary counts per status and timeline summary describes cells", () => {
  const models = [model("a", "operational"), model("b", "operational"), model("c", "down"), model("d", "unknown")];
  assert.deepEqual(summarizeModels(models), { operational: 2, degraded: 0, down: 1, unknown: 1 });
  const buckets = [
    { start: "2026-12-06T10:00:00Z", status: "operational", requests: 5, errors: 0, successRate: 100, p50LatencyMs: 10 },
    { start: "2026-12-06T11:00:00Z", status: "unknown", requests: 0, errors: 0, successRate: null, p50LatencyMs: null },
  ];
  assert.match(timelineSummary(buckets, "24 小时"), /共 2 格：正常 1 格，无数据 1 格/u);
  assert.match(timelineSummary([], "24 小时"), /暂无时间条数据/u);
});

test("title falls back to model id and window helpers validate input", () => {
  assert.equal(modelTitle({ modelId: "m1" }), "m1");
  assert.equal(modelTitle({ modelId: "m1", displayName: "  " }), "m1");
  assert.equal(modelTitle({ modelId: "m1", displayName: "展示名" }), "展示名");
  assert.deepEqual(MODEL_STATUS_WINDOWS.map((w) => w.value), ["1h", "6h", "24h", "7d"]);
  assert.equal(isModelStatusWindow("6h"), true);
  assert.equal(isModelStatusWindow("30d"), false);
  assert.deepEqual(MODEL_STATUS_FILTERS.map((f) => f.value), ["all", "operational", "degraded", "down", "unknown"]);
});

test("model status route is open to every signed-in user", () => {
  assert.equal(routeAllowed("model-status", false, false), true);
  assert.equal(routeAllowed("model-status", false, true), true);
  assert.equal(routeAllowed("model-status", true, true), true);
});
