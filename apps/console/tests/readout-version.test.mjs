import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import test from "node:test";
import { runInNewContext } from "node:vm";
import { renderToStaticMarkup } from "react-dom/server";
import ts from "typescript";
import * as ranges from "../src/usage-range.ts";

const require = createRequire(import.meta.url);
const source = await readFile(new URL("../src/components/ReadoutRail.tsx", import.meta.url), "utf8");
async function renderRail(canManagePlatform, canManageTeam, failUsage = false, hidden = false, overview = false) {
  const slots = [], effects = [], calls = [];
  const tab = new EventTarget();
  tab.hidden = hidden;
  let onInterval;
  let cursor = 0;
  const hooks = {
    useState(initial) {
      const index = cursor++;
      if (!(index in slots)) slots[index] = initial;
      return [slots[index], (value) => { slots[index] = value; }];
    },
    useEffect(effect) {
      const index = cursor++;
      if (!(index in slots)) { slots[index] = true; effects.push(effect); }
    },
    useCallback: (fn) => fn,
  };
  const imports = {
    react: hooks,
    "../auth.js": { useAuth: () => ({
      canManagePlatform, canManageTeam, teamId: "team", teams: [],
      team: { name: "测试团队", quotaCredits: "100", usedCredits: "25" },
      user: { email: "test@example.test" }, refreshSession: async () => { calls.push("refreshSession"); },
    }) },
    "../api.js": { api: async (path) => {
      calls.push(path);
      // 即使响应意外带标题，非平台视图也不能渲染到正文或悬浮提示。
      if (path === "/version") return { tag: "v0.102.5", subject: "修复控制台版本显示" };
      if (path.startsWith("/ops/dashboard")) return { topologyOps: { requests: 10, errorRequests: 1, p95LatencyMs: 20 } };
      if (path.startsWith("/devices/stats")) return { total: 0, active: 0, recentlyActive: 0 };
      if (path.startsWith("/devices")) return { devices: [] };
      if (path.startsWith("/usage")) {
        if (failUsage) throw new Error("暂时不可用");
        return { series: [] };
      }
      throw new Error(`Unexpected API ${path}`);
    } },
    "../usage-range.js": ranges,
    "./Gauge.js": { useCountUp: String },
    "./Icon.js": { Glyph: () => null },
    "./Select.js": { Select: () => null },
    "@shucode-platform/contracts/credits": { formatCreditsDisplay: String },
  };
  const shared = [];
  imports["../api.js"].sharedGet = (path, options) => {
    shared.push({ path, signal: options?.signal });
    return imports["../api.js"].api(path);
  };
  const exports = {};
  runInNewContext(ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText, {
    exports,
    AbortController, URLSearchParams,
    document: tab,
    window: { setInterval: fn => { onInterval = fn; return 1; }, clearInterval: () => {} },
    require: (name) => imports[name] ?? require(name),
  });
  const cleanups = [];
  const render = () => {
    cursor = 0;
    const html = renderToStaticMarkup(exports.ReadoutRail({ overview }));
    effects.splice(0).forEach((effect) => cleanups.push(effect()));
    return html;
  };
  render();
  await new Promise(setImmediate);
  return { html: render(), calls, shared, tab, onInterval, unmount: () => cleanups.forEach(cleanup => cleanup?.()) };
}

test("readout supplies one cancellation signal to its shared series, device and hourly requests", async () => {
  const { shared, unmount } = await renderRail(true, true);
  assert.deepEqual(shared.map(({ path }) => path.split("?")[0]), ["/usage/series", "/devices/stats", "/ops/overview"]);
  assert.equal(shared[1].path, "/devices/stats?teamId=team");
  assert.equal(shared[2].path, "/ops/overview?hours=1");
  assert.ok(shared.every(({ signal }) => signal instanceof AbortSignal && !signal.aborted && signal === shared[0].signal));
  unmount();
  assert.ok(shared.every(({ signal }) => signal.aborted));
});

test("root sees the software tag and update title without querying config releases", async () => {
  const { html, calls } = await renderRail(true, true);
  assert.match(html, /v0\.102\.5/);
  assert.match(html, /class="note"[^>]*>修复控制台版本显示/);
  assert.ok(!calls.includes("/releases"));
});

test("members and team admins see the tag, retain balance and never render update titles", async () => {
  for (const manageTeam of [false, true]) {
    const { html } = await renderRail(false, manageTeam);
    assert.match(html, /v0\.102\.5/);
    assert.match(html, /团队余额/);
    assert.match(html, />75</);
    assert.doesNotMatch(html, /修复控制台版本显示|class="note"/);
  }
});

test("usage errors do not replace the software version with a config revision", async () => {
  const { html } = await renderRail(true, true, true);
  assert.match(html, /读数加载失败/);
  assert.match(html, /v0\.102\.5/);
  assert.doesNotMatch(html, />R\d+</);
});

test("hidden tabs do no polling and a visible tab reads a single scoped daily series", async () => {
  const { calls, tab, onInterval } = await renderRail(false, true, false, true);
  onInterval();
  assert.deepEqual(calls, []);
  tab.hidden = false;
  tab.dispatchEvent(new Event("visibilitychange"));
  await new Promise(setImmediate);
  const usage = calls.filter(path => path.startsWith("/usage"));
  assert.equal(usage.length, 1);
  assert.match(usage[0], /^\/usage\/series\?/);
  const query = new URLSearchParams(usage[0].split("?")[1]);
  assert.equal(query.get("teamId"), "team");
  assert.equal(query.get("granularity"), "day");
  assert.equal(calls.filter(path => path === "refreshSession").length, 1);
});

test("overview shares its cold dashboard read with the rail, other pages keep a separate hourly read", async () => {
  const { calls } = await renderRail(true, true, false, false, true);
  assert.equal(calls.filter(path => path === "/ops/dashboard?period=30d").length, 1);
  assert.ok(!calls.some(path => path.startsWith("/ops/overview")));
  const member = await renderRail(false, false, false, false, true);
  assert.ok(!member.calls.some(path => path.startsWith("/ops/")));
});
