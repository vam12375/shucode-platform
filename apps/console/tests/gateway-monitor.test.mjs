import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import test from "node:test";
import { runInNewContext } from "node:vm";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import ts from "typescript";
import * as time from "../src/time.ts";

const require = createRequire(import.meta.url);
const source = await readFile(new URL("../src/pages/GatewayMonitor.tsx", import.meta.url), "utf8");
function compile(imports) {
  const exports = {};
  runInNewContext(ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2022 },
  }).outputText, {
    exports, AbortController, performance, setTimeout, clearTimeout,
    require(name) {
      return imports[name] ?? ({
        "../time.js": time,
        "../components/StatusChip.js": { Chip: ({ children }) => children },
        "../api.js": {}, "./useOpsPolling.js": {}, "./gateway-monitor.css": {},
      })[name] ?? require(name);
    },
  });
  return exports;
}

const { GatewayReadings } = compile({});
const render = report => renderToStaticMarkup(createElement(GatewayReadings, { report }));
const sample = {
  sampledAt: "2026-01-01T02:15:40Z", active: 25, limit: 100, queued: 3,
  queueLimit: 15, waitSeconds: 12, rejected: 2, timedOut: 4, egressMbps: 91.5,
  capacityMbps: 100, pauseMbps: 90, resumeMbps: 75, paused: true, ttftP95Ms: 243,
  ttftSamples: 6, streams: 8, stalled: 2, interrupted: 1,
};
const live = (props = {}) => render({ status: "live", snapshot: { ...sample, ...props } });

test("gateway displays measured egress, both thresholds and independent first-content and completion samples", () => {
  const html = live();
  for (const text of ["网关视角", "10:15:40", "最近 60 秒", "暂停放行", "91.5", "低水位 75", "高水位 90",
    "6 条 · 含排队", "已结束 8 条", "25.0%", "12.5%", "队满拒绝 2 次", "排队超时 4 次"]) {
    assert.ok(html.includes(text), text);
  }
  assert.match(live({ queued: 15 }), /队列已满/);
  assert.match(live({ queued: 0, queueLimit: 0 }), /超限即拒绝/);
});

test("empty samples, true zero and disabled or unavailable bandwidth have separate meanings", () => {
  const empty = live({ ttftSamples: 0, streams: 0, stalled: 0, interrupted: 0, egressMbps: null, paused: false, queued: 0 });
  assert.match(empty, /暂无首字样本/);
  assert.match(empty, /暂无已结束的流/);
  assert.match(empty, /出口采样不可用/);
  assert.doesNotMatch(empty, /正常放行|>0\.0%|>243</);
  const zero = live({ ttftSamples: 0, stalled: 0, interrupted: 0, capacityMbps: 0, paused: false, queued: 0 });
  assert.match(zero, /未启用带宽保护/);
  assert.doesNotMatch(zero, /低水位|高水位|Infinity|NaN/);
  assert.equal(zero.match(/>0\.0%</g).length, 2);
});

test("unavailable reports never display stale counts", () => {
  for (const [status, text] of [["missing", "尚未收到"], ["unconfigured", "未配置"], ["error", "读取网关数据失败"], ["stale", "快照已过期"]]) {
    const html = render({ status, sampledAt: sample.sampledAt, snapshot: sample });
    assert.ok(html.includes(text));
    assert.doesNotMatch(html, /并发占用|正常放行|91\.5/);
  }
});

test("gateway polling bypasses cache, ignores aborted results and expires delayed samples", async () => {
  let read, value, delay;
  const { GatewayMonitor } = compile({
    react: { useState: () => [undefined, (next) => { value = next; }], useEffect() {}, useCallback: (fn) => fn },
    "./useOpsPolling.js": { useOpsPolling(fn, ms) { read = fn; delay = ms; return {}; } },
    "../api.js": { async api(path, options) {
      assert.equal(path, "/ops/gateway-stats");
      assert.equal(options.cache, "no-store");
      return { status: "live", snapshot: sample, validForMs: 0 };
    } },
  });
  GatewayMonitor();
  assert.equal(delay, 2000);
  await read(AbortSignal.abort());
  assert.equal(value, undefined);
  await read(new AbortController().signal);
  assert.equal(value.status, "stale");
});
