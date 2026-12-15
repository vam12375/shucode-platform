import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { runInNewContext } from "node:vm";
import ts from "typescript";
import * as costs from "../src/usage-costs.ts";
import * as reasoning from "../src/usage-reasoning.ts";
import * as time from "../src/time.ts";
import * as ranges from "../src/usage-range.ts";
import * as aggregate from "../src/usage-aggregate.ts";

const sources = Object.fromEntries(await Promise.all(["Usage", "Audit"].map(async (name) => [name, ts.transpileModule(
  await readFile(new URL(`../src/pages/${name}.tsx`, import.meta.url), "utf8"),
  { compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2022 } },
).outputText])));
const usage = (id) => ({ id, requestId: id, userId: "user", teamId: "team", model: id, modelDisplayName: id,
  upstreamModel: "private-upstream", providerId: "private-provider", inputTokens: 1, outputTokens: 1,
  cacheReadTokens: 0, cacheCreationTokens: 0, creditsMicro: 0, status: "ok", createdAt: "2026-10-26T00:00:00Z" });
const audit = (id) => ({ id, action: id, targetType: "team", targetId: "team", detail: null, actorEmail: "fixture@example.test", createdAt: "2026-10-26T00:00:00Z" });
const response = (kind, id, nextCursor = null) => kind === "Usage"
  ? { records: [usage(id)], aggregates: [], nextCursor, costSummary: null }
  : { logs: [audit(id)], nextCursor };
function nodes(tree, predicate) {
  if (Array.isArray(tree)) return tree.flatMap((node) => nodes(node, predicate));
  if (!tree || typeof tree !== "object") return [];
  return [...(predicate(tree) ? [tree] : []), ...nodes(tree.props?.children, predicate)];
}
function text(tree) {
  if (Array.isArray(tree)) return tree.map(text).join("");
  if (!tree || typeof tree !== "object") return tree ?? "";
  return text(tree.props?.children);
}
async function mount(kind, loader, metadataLoader, batchLoader, summaryLoader) {
  const slots = [], effects = [], calls = [], metadataCalls = [], summaryCalls = [], batchCalls = [], toasts = [];
  let exportResponse;
  let cursor = 0, dirty = false;
  let auth = { teamId: "team-a", teams: [], user: { id: "user", email: "fixture@example.test" }, canManagePlatform: true, canManageTeam: true };
  const memo = (fn, deps) => {
    const i = cursor++;
    if (!(i in slots) || deps.some((dep, j) => dep !== slots[i].deps[j])) slots[i] = { deps, value: fn() };
    return slots[i].value;
  };
  const hooks = {
    useState(initial) { const i = cursor++; if (!(i in slots)) slots[i] = typeof initial === "function" ? initial() : initial;
      return [slots[i], (value) => { slots[i] = typeof value === "function" ? value(slots[i]) : value; dirty = true; }]; },
    useRef(initial) { const i = cursor++; if (!(i in slots)) slots[i] = { current: initial }; return slots[i]; },
    useMemo: memo,
    useCallback: (fn, deps) => memo(() => fn, deps),
    useEffect(effect, deps) { const i = cursor++;
      if (!(i in slots) || deps.some((dep, j) => dep !== slots[i].deps[j])) {
        slots[i]?.cleanup?.(); slots[i] = { deps };
        effects.push(() => { slots[i].cleanup = effect(); });
      }
    },
  };
  const page = {}, jsx = (type, props) => ({ type, props });
  runInNewContext(sources[kind], {
    exports: page, URLSearchParams, AbortController, Error, window: { setTimeout, clearTimeout },
    fetch: async () => exportResponse,
    require(name) {
      if (name === "react") return hooks;
      if (name === "react/jsx-runtime") return { jsx, jsxs: jsx };
      if (name === "../auth.js") return { useAuth: () => auth };
      if (name === "../api.js") {
        const api = async (path, init, shared = false) => {
          const query = new URL(path, "https://fixture.invalid");
          if (["/teams", "/users", "/providers", "/models", "/devices"].includes(query.pathname)) {
            metadataCalls.push({ path: query.pathname, params: query.searchParams, signal: init?.signal, shared });
            return metadataLoader ? metadataLoader(query.pathname, { ...auth }) : { [query.pathname.slice(1)]: [] };
          }
          if (query.pathname === "/usage/records" || query.pathname === "/audit") {
            calls.push({ path, signal: init?.signal, params: query.searchParams, teamId: auth.teamId, canManagePlatform: auth.canManagePlatform });
            return loader ? loader(query.searchParams, { ...auth }) : response(kind, query.searchParams.get("cursor") ? "page-two" : "page-one", query.searchParams.has("cursor") ? null : "cursor-next");
          }
          if (query.pathname === "/usage/summary") {
            summaryCalls.push({ path, params: query.searchParams, teamId: auth.teamId, canManagePlatform: auth.canManagePlatform });
            return summaryLoader ? summaryLoader(query.searchParams, { ...auth }) : { aggregates: [], modelOptions: [], costSummary: null };
          }
          if (query.pathname === "/usage/series/batch") {
            batchCalls.push(query.searchParams);
            return batchLoader ? batchLoader(query.searchParams, { ...auth }, init.signal) : { series: [] };
          }
          throw new Error(`Unexpected fixture API ${path}`);
        };
        return { api, sharedGet: (path, init) => api(path, init, true), apiUrl: (path) => path };
      }
      if (name === "@shucode-platform/contracts/credits") return { MICRO_CREDITS_PER_CREDIT: 100_000_000, formatCreditsDisplay: String };
      if (name === "../usage-costs.js") return costs;
      if (name === "../usage-reasoning.js") return reasoning;
      if (name === "../time.js") return time;
      if (name === "../usage-range.js") return ranges;
      if (name === "../usage-aggregate.js") return aggregate;
      if (name === "../components/UsageDateRange.js") return { UsageDateRange: "UsageDateRange" };
      if (name === "../components/UsageModel.js") return { UsageModel: "UsageModel" };
      if (name === "../components/UsageModelSummary.js") return { UsageModelSummary: "UsageModelSummary" };
      if (name === "../components/UsageModelComposition.js") return { UsageModelComposition: "UsageModelComposition" };
      if (name === "../components/charts.js") return { ComposedTrendChart: "chart", ModelDonutChart: "donut" };
      if (name === "../components/PolarPlots.js") return { PolarTrendChart: "chart", PolarBarChart: "bar-chart", PolarBars: "bars", PolarSegments: "segments", RecordHeatmap: "heatmap", polarCompact: String };
      if (name === "../components/polar-colors.js") return { entityColor: () => "#3D93D6" };
      // VM 只验证分页行为，新增布局样式与现有样式一样由浏览器加载。
      if (name === "./polar-metrics.css" || name === "./polar-ops-layout.css") return {};
      if (name === "../components/Feedback.js") return { toastErr: (message) => toasts.push(message) };
      if (name === "../components/Gauge.js") return { formatPct: String };
      if (name === "../components/Select.js") return { Select: "Select" };
      if (name === "../components/StatusChip.js") return { Chip: "Chip", Notice: "Notice" };
      // 图标只做视觉强化：VM 测试按空组件桩渲染，不引入真实 SVG 输出。
      if (name === "lucide-react") return new Proxy({}, { get: () => () => null });
      if (name === "../components/Icon.js") return { Glyph: () => null, PageTitle: (props) => props.children };
      throw new Error(`Unexpected import ${name}`);
    },
  });
  const render = () => { cursor = 0; dirty = false; const tree = page[`${kind}Page`](); effects.splice(0).forEach((effect) => effect()); return tree; };
  const settle = async () => {
    for (let i = 0; i < 12; i++) { await new Promise(setImmediate); if (!dirty) break; render(); }
    return render();
  };
  const button = (direction) => nodes(render(), (node) => node.type === "button" && node.props["aria-label"] === `${kind === "Usage" ? "最近请求" : "审计日志"}${direction}页`)[0];
  const shown = () => kind === "Usage" ? nodes(render(), (node) => node.type === "UsageModel").map((node) => node.props.record.id)
    : nodes(render(), (node) => node.type === "tbody").flatMap((node) => nodes(node, (row) => row.type === "tr")).map((node) => text(node)).filter((value) => !value.includes("加载中"));
  render(); await settle();
  return { render, settle, calls, metadataCalls, summaryCalls, batchCalls, toasts, button, shown,
    setAuth(patch) { auth = { ...auth, ...patch }; render(); },
    exportCSV(response) {
      exportResponse = response;
      nodes(render(), node => node.type === "button" && text(node) === "导出 CSV")[0].props.onClick();
      return settle();
    },
    setPageSize(size) { nodes(render(), (node) => node.type === "Select" && node.props.ariaLabel?.endsWith("每页条数"))[0].props.onChange(String(size)); render(); },
    filterStatus(value) { nodes(render(), (node) => node.type === "Select" && node.props.ariaLabel === "按状态筛选")[0].props.onChange(value); render(); },
    rangeApply(preset, from, to) { nodes(render(), (node) => node.type === "UsageDateRange")[0].props.onApply(preset, from, to); render(); },
    filterModel(value) { nodes(render(), (node) => node.type === "Select" && node.props.ariaLabel === "按模型筛选")[0].props.onChange(value); render(); },
  };
}

for (const kind of ["Usage", "Audit"]) {
  test(`${kind}: previous and next replace the fixed page and reuse its keyset cursor`, async () => {
    const ui = await mount(kind);
    assert.equal(ui.summaryCalls.length, kind === "Usage" ? 1 : 0);
    assert.equal(ui.calls[0].params.get("limit"), kind === "Usage" ? "100" : "50");
    assert.equal(ui.button("上一").props.disabled, true);
    ui.button("下一").props.onClick(); await ui.settle();
    assert.equal(ui.calls.at(-1).params.get("cursor"), "cursor-next");
    assert.equal(ui.shown().length, 1, "page two replaces page one instead of appending rows");
    assert.match(ui.shown().join(""), /page-two/);
    assert.match(text(ui.render()), /第 2 页/);
    assert.equal(ui.button("下一").props.disabled, true);
    ui.button("上一").props.onClick(); await ui.settle();
    assert.equal(ui.calls.at(-1).params.has("cursor"), false);
    assert.match(ui.shown().join(""), /page-one/);
    assert.match(text(ui.render()), /第 1 页/);
    assert.equal(ui.summaryCalls.length, kind === "Usage" ? 1 : 0, "翻页不得再次汇总");
    assert.equal(ui.batchCalls.length, kind === "Usage" ? 1 : 0);
    assert.ok(ui.calls.every((call) => !call.params.has("offset") && !call.params.has("page")));
  });

  test(`${kind}: changing page size clears the cursor stack and starts a bounded first page`, async () => {
    const ui = await mount(kind);
    ui.button("下一").props.onClick(); await ui.settle();
    ui.setPageSize(20); await ui.settle();
    assert.equal(ui.summaryCalls.length, kind === "Usage" ? 1 : 0);
    assert.equal(ui.calls.at(-1).params.get("limit"), "20");
    assert.equal(ui.calls.at(-1).params.has("cursor"), false);
    assert.equal(ui.button("上一").props.disabled, true);
    assert.match(text(ui.render()), /第 1 页/);
  });

  test(`${kind}: a late old-team page cannot replace a new permission scope or restore its cursor`, async () => {
    let resolveOld;
    const ui = await mount(kind, (params, scope) => {
      if (params.has("cursor")) return new Promise((resolve) => { resolveOld = resolve; });
      return response(kind, scope.teamId === "team-b" ? "new-scope" : "old-scope", "cursor-next");
    });
    ui.button("下一").props.onClick();
    ui.setAuth({ teamId: "team-b", canManagePlatform: false, canManageTeam: false });
    assert.deepEqual(ui.shown(), [], "previous scope is hidden before the new response");
    await ui.settle();
    resolveOld(response(kind, "late-private-scope", "wrong-cursor")); await ui.settle();
    assert.match(ui.shown().join(""), /new-scope/);
    assert.doesNotMatch(ui.shown().join(""), /private|old-scope/);
    assert.equal(ui.calls.at(-1).params.has("cursor"), false);
    assert.equal(ui.button("上一").props.disabled, true);
    assert.match(text(ui.render()), /第 1 页/);
  });
}

test("Usage: same-identity session updates reuse metadata but refresh team labels and personal email", async () => {
  const ui = await mount("Usage");
  assert.deepEqual(ui.metadataCalls.map(call => call.path), ["/users", "/providers", "/models"]);
  assert.ok(ui.metadataCalls.every(call => call.signal instanceof AbortSignal && !call.signal.aborted));
  const teams = [{ id: "team", name: "更新团队", quotaCredits: "100", usedCredits: "96", unlimited: false }];
  ui.setAuth({ user: { id: "user", email: "fixture@example.test" }, teams });
  await ui.settle();
  assert.equal(ui.metadataCalls.length, 3);
  assert.equal(ui.calls.length, 1);
  assert.equal(ui.batchCalls.length, 1);
  assert.match(text(ui.render()), /更新团队/);
  assert.ok(nodes(ui.render(), node => node.type === "Notice" && node.props.k === "更新团队").length);

  ui.setAuth({ canManagePlatform: false, canManageTeam: true });
  await ui.settle();
  assert.ok(ui.metadataCalls.slice(0, 3).every(call => call.signal.aborted));
  assert.deepEqual(ui.metadataCalls.slice(3).map(call => call.path), ["/users"]);
  ui.setAuth({ canManageTeam: false });
  await ui.settle();
  assert.deepEqual(ui.metadataCalls.slice(4).map(call => call.path), []);
  ui.setAuth({ user: { id: "user", email: "changed@example.test" } });
  await ui.settle();
  assert.equal(ui.metadataCalls.length, 4);
  assert.match(text(ui.render()), /changed@example\.test/);
  assert.doesNotMatch(text(ui.render()), /fixture@example\.test/);
});

test("Usage: manual refresh reloads the summary and metadata retry leaves usage intact", async () => {
  let fail = true;
  const ui = await mount("Usage", undefined, path => {
    if (fail && path === "/providers") throw new Error("供应商暂不可用");
    return { [path.slice(1)]: [] };
  });
  assert.match(text(ui.render()), /供应商暂不可用/);
  assert.deepEqual(ui.shown(), ["page-one"]);
  fail = false;
  nodes(ui.render(), node => node.type === "button" && text(node) === "重试")[0].props.onClick();
  await ui.settle();
  assert.doesNotMatch(text(ui.render()), /供应商暂不可用/);
  assert.equal(ui.calls.length, 1);
  assert.equal(ui.metadataCalls.length, 6);
  assert.equal(ui.metadataCalls.at(-1).shared, false);
  nodes(ui.render(), node => node.type === "button" && text(node) === "刷新")[0].props.onClick();
  await ui.settle();
  assert.equal(ui.calls.length, 2);
  assert.equal(ui.summaryCalls.length, 2);
  assert.equal(ui.metadataCalls.length, 9);
  assert.equal(ui.metadataCalls.at(-1).shared, false);
  assert.equal(ui.batchCalls.length, 1);
});

test("Usage: late metadata cannot overwrite a new team or restore its error", async () => {
  const old = Promise.withResolvers();
  const ui = await mount("Usage", undefined, (path, { teamId }) => {
    if (path !== "/users") return { [path.slice(1)]: [] };
    return teamId === "team-a" ? old.promise : { users: [{ id: "user", email: "new@example.test" }] };
  });
  ui.setAuth({ teamId: "team-b" });
  await ui.settle();
  assert.ok(ui.metadataCalls.slice(0, 3).every(call => call.signal.aborted));
  assert.equal(ui.metadataCalls.length, 6);
  old.reject(new Error("旧团队加载失败"));
  await ui.settle();
  assert.doesNotMatch(text(ui.render()), /旧团队加载失败/);
  assert.match(text(ui.render()), /new@example\.test/);
});

test("Usage: CSV concurrency errors respect Retry-After and use five seconds when missing", async () => {
  const ui = await mount("Usage");
  await ui.exportCSV(new Response(null, { status: 429, headers: { "retry-after": "12" } }));
  await ui.exportCSV(new Response(null, { status: 429 }));
  assert.equal(ui.toasts.length, 2);
  assert.match(ui.toasts[0], /建议等待 12 秒/);
  assert.match(ui.toasts[1], /建议等待 5 秒/);
});

test("Usage: filters reset pagination and ignore an in-flight page from the old filter", async () => {
  let resolveOld;
  const ui = await mount("Usage", (params) => {
    if (params.has("cursor")) return new Promise((resolve) => { resolveOld = resolve; });
    return response("Usage", params.get("status") === "error" ? "filtered-error" : "unfiltered", "cursor-next");
  });
  ui.button("下一").props.onClick();
  ui.filterStatus("error"); await ui.settle();
  resolveOld(response("Usage", "late-old-filter", "wrong-cursor")); await ui.settle();
  assert.deepEqual(ui.shown(), ["filtered-error"]);
  assert.equal(ui.calls.at(-1).params.get("status"), "error");
  assert.equal(ui.calls.at(-1).params.has("cursor"), false);
  assert.equal(ui.button("上一").props.disabled, true);
});


test("Usage: pending scope changes hide old model and account options without clearing a valid selected model", async () => {
  for (const patch of [{ teamId: "team-b" }, { canManagePlatform: false, canManageTeam: true }]) {
    let pending = false, resolveUsage, resolveSummary;
    const metadata = [];
    const metadataResult = (path, label) => {
      if (path === "/teams") return { teams: [{ id: "old-team", name: `${label}团队`, quotaCredits: "10", usedCredits: "9.5", unlimited: false }] };
      if (path === "/users") return { users: [{ id: "account", email: `${label}@fixture.test` }] };
      if (path === "/providers") return { providers: [{ id: "provider", name: `${label}供应商`, enabled: true }] };
      if (path === "/models") return { models: [{ modelId: "stable-public", displayName: `${label}目录`, enabled: true }] };
      return { devices: [] };
    };
    const ui = await mount("Usage", () => pending
      ? new Promise((resolve) => { resolveUsage = resolve; })
      : response("Usage", "old-row"),
    (path) => pending ? new Promise((resolve) => metadata.push({ path, resolve })) : metadataResult(path, "旧范围"),
    undefined,
    () => pending
      ? new Promise((resolve) => { resolveSummary = resolve; })
      : { aggregates: [], modelOptions: [{ modelId: "stable-public", displayName: "旧范围模型", enabled: true }], costSummary: null });
    ui.filterModel("stable-public"); await ui.settle();
    const modelSelect = () => nodes(ui.render(), (node) => node.type === "Select" && node.props.ariaLabel === "按模型筛选")[0];
    const userSelect = () => nodes(ui.render(), (node) => node.type === "Select" && node.props.ariaLabel === "按用户筛选")[0];
    assert.ok(Array.from(modelSelect().props.options).some((option) => option.label === "旧范围模型"));
    assert.ok(Array.from(userSelect().props.options).some((option) => option.label === "旧范围@fixture.test"));
    pending = true;
    ui.setAuth(patch);
    assert.deepEqual(Array.from(modelSelect().props.options, (option) => option.value), [""], "old response options and old root catalog fallback are immediately hidden");
    assert.deepEqual(Array.from(userSelect().props.options, (option) => option.value), [""], "old account metadata is not shown while the new scope loads");
    assert.equal(nodes(ui.render(), (node) => node.type === "Notice" && node.props.k === "旧范围团队").length, 0);
    assert.equal(modelSelect().props.value, "stable-public", "the selected model remains stable while its fresh options load");
    resolveUsage(response("Usage", "new-row"));
    resolveSummary({ aggregates: [], modelOptions: patch.canManagePlatform === false ? [{ modelId: "stable-public", displayName: "新范围模型", enabled: true }] : [], costSummary: null });
    for (const { path, resolve } of metadata) resolve(metadataResult(path, "新范围"));
    await ui.settle();
    assert.equal(modelSelect().props.value, "stable-public");
    assert.ok(Array.from(modelSelect().props.options).some((option) => option.label.startsWith("新范围")));
    assert.ok(Array.from(modelSelect().props.options).every((option) => !option.label.includes("旧范围")));
    assert.ok(Array.from(userSelect().props.options).every((option) => !option.label.includes("旧范围")));
    assert.equal(ui.calls.at(-1).params.get("model"), "stable-public");
  }
});

test("Usage: one-day, multi-day and rolling ranges query automatic granularity and synchronize both charts", async () => {
  const ui = await mount("Usage");
  const listCalls = ui.calls.length;
  const charts = () => nodes(ui.render(), (node) => node.type === "chart");
  ui.rangeApply("custom", "2026-10-10", "2026-10-10"); await ui.settle();
  assert.equal(ui.batchCalls.at(-1).get("granularity"), "hour");
  assert.equal(ui.batchCalls.at(-1).get("from"), "2026-10-09T16:00:00");
  assert.deepEqual(charts().map((node) => node.props.data.length), [24, 24]);
  ui.rangeApply("custom", "2026-10-10", "2026-10-11"); await ui.settle();
  assert.equal(ui.batchCalls.at(-1).get("granularity"), "day");
  assert.deepEqual(charts().map((node) => node.props.data.length), [2, 2]);
  ui.rangeApply("last24h", "", ""); await ui.settle();
  const rolling = ui.batchCalls.at(-1);
  assert.equal(rolling.get("granularity"), "hour");
  assert.equal(Date.parse(`${rolling.get("to")}Z`) - Date.parse(`${rolling.get("from")}Z`), 86_400_000);
  assert.deepEqual(charts().map((node) => node.props.data.length), [25, 25]);
  const count = ui.batchCalls.length;
  ui.render(); ui.render(); await ui.settle();
  assert.equal(ui.batchCalls.length, count, "ordinary renders do not advance the rolling window or refetch");
  assert.equal(ui.calls.length, listCalls, "chart ranges never modify recent-request date filters or pagination");
  ui.rangeApply("custom", "2026-02-31", "2026-03-01"); await ui.settle();
  assert.equal(ui.batchCalls.length, count, "an invalid custom date never issues a series query");
});

test("Usage: a pending previous range cannot repopulate either chart after a new range is applied", async () => {
  let resolveOld;
  const ui = await mount("Usage", undefined, undefined, (params) => {
    if (params.get("from") === "2026-10-09T16:00:00") return new Promise((resolve) => { resolveOld = resolve; });
    return { series: [] };
  });
  const chartSizes = () => nodes(ui.render(), (node) => node.type === "chart").map((node) => node.props.data.length);
  ui.rangeApply("custom", "2026-10-10", "2026-10-10");
  assert.deepEqual(chartSizes(), [0, 0], "old chart rows disappear immediately when the active window changes");
  await new Promise(setImmediate);
  assert.equal(typeof resolveOld, "function", "the old range remains in flight");
  ui.rangeApply("custom", "2026-10-12", "2026-10-13"); await ui.settle();
  assert.deepEqual(chartSizes(), [2, 2]);
  resolveOld({ series: [] }); await ui.settle();
  assert.deepEqual(chartSizes(), [2, 2], "late old rows cannot change the window or repopulate its 24 hour buckets");
});

test("Usage: one grouped query produces both stacked layers and weighted cache rates", async () => {
  const bucket = (hour, creditsMicro, cacheReadTokens = 0, inputTokens = 0) => ({ bucketStart: `2026-10-10T${hour}:00:00`, requests: 1, creditsMicro, cacheReadTokens, inputTokens, cacheCreationTokens: 0 });
  const ui = await mount("Usage", undefined, undefined, (params) => {
    if (params.get("from") !== "2026-10-09T16:00:00") return { series: [] };
    return { series: [
      { groupId: "gpt-a", modelDisplayName: "模型 A", ...bucket("00", 100_000_000, 2, 5) },
      { groupId: "gpt-a", modelDisplayName: "模型 A", ...bucket("01", 400_000_000, 7, 1) },
      { groupId: "claude-b", modelDisplayName: "模型 B", ...bucket("00", 500_000_000, 1, 2) },
      { groupId: "claude-b", modelDisplayName: "模型 B", ...bucket("01", 100_000_000, 2, 0) },
    ] };
  });
  const listCalls = ui.calls.length;
  ui.rangeApply("custom", "2026-10-10", "2026-10-10"); await ui.settle();
  const charts = nodes(ui.render(), (node) => node.type === "chart");
  assert.equal(charts[0].props.stacked, true);
  assert.deepEqual(Array.from(charts[0].props.series, (series) => series.label), ["模型 B", "模型 A"]);
  assert.equal(charts[0].props.data[0]["model:gpt-a"], 1);
  assert.equal(charts[0].props.data[0]["model:claude-b"], 5);
  assert.equal(charts[0].props.data[1]["model:gpt-a"], 4);
  assert.equal(charts[0].props.data[1]["model:claude-b"], 1, "model proportions change by bucket instead of being copied from a global share");
  assert.equal(charts[0].props.data[2]["model:gpt-a"], 0);
  assert.equal(charts[1].props.data[0].hitRate, 30);
  assert.equal(charts[1].props.data[1].hitRate, 90);
  assert.equal(charts[1].props.data[2].hitRate, null, "a missing prompt denominator remains unknown");
  assert.equal(charts[1].props.reference.value, 60, "the reference is weighted by the same actual prompt tokens");
  assert.equal(ui.calls.length, listCalls, "model discovery and model series never replace the current recent-request page");
  assert.equal(ui.batchCalls.at(-1).get("groupBy"), "model");
  assert.deepEqual(ui.batchCalls.at(-1).getAll("groupId"), []);
  assert.equal(ui.batchCalls.at(-1).has("limit"), false);
});

test("Usage: aborts obsolete batch and page requests on identity changes", async () => {
  const old = Promise.withResolvers();
  let signal;
  const ui = await mount("Usage", undefined, undefined, (_params, scope, requestSignal) => {
    if (scope.teamId !== "team-a") return { series: [] };
    signal = requestSignal;
    return old.promise;
  });
  ui.setAuth({ teamId: "team-b", canManagePlatform: false, canManageTeam: false });
  await ui.settle();
  assert.equal(signal.aborted, true);
  assert.equal(ui.calls[0].signal.aborted, true);
  old.resolve({ series: [{ groupId: "private-old-model", modelDisplayName: "hidden" }] });
  await ui.settle();
  assert.equal(ui.batchCalls.length, 2);
  assert.ok(ui.batchCalls.every(params => !params.has("groupId")));
  assert.ok(nodes(ui.render(), node => node.type === "chart").every(node => !node.props.series.some(series => series.label === "hidden")));
});

test("Usage: request ID input waits for a pause, Enter applies immediately and day end includes microseconds", async () => {
  const ui = await mount("Usage");
  const input = () => nodes(ui.render(), node => node.props?.placeholder === "request ID")[0];
  for (const value of ["r", "req", "req-1"]) input().props.onChange({ target: { value } });
  await ui.settle();
  assert.equal(ui.calls.length, 1);
  input().props.onKeyDown({ key: "Enter", nativeEvent: { isComposing: false } });
  await ui.settle();
  assert.equal(ui.calls[1].params.get("requestId"), "req-1");
  input().props.onChange({ target: { value: "req-2" } });
  await ui.settle();
  await new Promise(resolve => setTimeout(resolve, 340));
  await ui.settle();
  assert.equal(ui.calls.length, 3);
  assert.equal(ui.summaryCalls.length, 3);
  assert.equal(ui.summaryCalls.at(-1).params.get("requestId"), "req-2");
  assert.equal(ui.batchCalls.length, 1);
  assert.equal(time.shanghaiDayEndUtc("2026-10-26"), "2026-10-26T15:59:59.999999999");
});

test("Usage: device lookup runs only for the opened record", async () => {
  const ui = await mount("Usage", () => ({ records: [{ ...usage("req-1"), deviceTokenId: "device-123" }], nextCursor: null }));
  assert.equal(ui.metadataCalls.some(call => call.path === "/devices"), false);
  nodes(ui.render(), node => node.props?.["aria-label"] === "查看请求详情 req-1")[0].props.onClick();
  await ui.settle();
  const lookup = ui.metadataCalls.at(-1);
  assert.equal(lookup.path, "/devices");
  assert.equal(lookup.params.get("id"), "device-123");
  assert.equal(lookup.params.get("limit"), "1");
  assert.ok(lookup.shared);
});

test("Usage: a slow or failed summary leaves a loaded page available and can be retried separately", async () => {
  const pending = Promise.withResolvers();
  let first = true;
  const ui = await mount("Usage", undefined, undefined, undefined, () => {
    if (!first) return { aggregates: [], modelOptions: [], costSummary: null };
    first = false;
    return pending.promise;
  });
  assert.match(text(ui.render()), /正在加载汇总/);
  assert.doesNotMatch(text(ui.render()), /加载失败/);
  pending.reject(new Error("汇总暂不可用"));
  await ui.settle();
  assert.match(text(ui.render()), /汇总暂不可用/);
  assert.deepEqual(ui.shown(), ["page-one"]);
  nodes(ui.render(), node => node.type === "button" && text(node) === "重试")[0].props.onClick();
  await ui.settle();
  assert.equal(ui.summaryCalls.length, 2);
  assert.equal(ui.calls.length, 1);
  assert.equal(ui.batchCalls.length, 1);
  assert.doesNotMatch(text(ui.render()), /正在加载汇总|汇总暂不可用/);
});
