import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import test from "node:test";
import { runInNewContext } from "node:vm";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import ts from "typescript";

const require = createRequire(import.meta.url);
const compiled = ts.transpileModule(await readFile(new URL("../src/components/PolarPlots.tsx", import.meta.url), "utf8"), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2022 },
}).outputText;
function plots(overrides = {}) {
  const exports = {};
  const imports = { "./polar-colors.js": {}, "./PolarTooltip.js": { PolarTooltip: () => null }, "./polar-plots.css": {} };
  runInNewContext(compiled, { exports, require: name => imports[name] ?? require(name), ...overrides });
  return exports;
}
const series = [{ key: "errors", label: "错误", kind: "bar", color: "gray", colorAt: (_, value) => value > 8 ? "red" : "gray" }];

test("seven-day bars share SVG paths by color, keep a positive width and use one keyboard target", () => {
  const data = Array.from({ length: 2017 }, (_, i) => ({ label: String(i), errors: i % 10 + 1 }));
  const html = renderToStaticMarkup(createElement(plots().PolarBarChart, { data, series }));
  assert.equal(html.match(/<path /g).length, 2);
  assert.match(html, /fill="red"/);
  assert.match(html, /fill="gray"/);
  const widths = Array.from(html.matchAll(/h([0-9.]+)v/g), match => Number(match[1]));
  assert.equal(widths.length, 2017);
  assert.ok(widths.every(width => width > 0 && width <= 184 / 2017));
  assert.equal(html.match(/role="slider"/g).length, 1);
  assert.match(html, /aria-valuemax="2017"/);
});

test("a gap between latency buckets stays disconnected and an unavailable value stays unknown", () => {
  const data = [null, 1, 2, null, 4, 5].map((p95, i) => ({ label: String(i), p95 }));
  const latency = [{ key: "p95", label: "P95", kind: "line", color: "blue" }];
  const html = renderToStaticMarkup(createElement(plots().PolarTrendChart, { data, series: latency, area: false }));
  assert.equal(html.match(/class="polar-plot-line"/g).length, 2);
  assert.match(html, /aria-valuetext="0 P95 —"/);
  assert.doesNotMatch(html, /NaN|Infinity/);
});

test("pointer moves coalesce within a frame and never replace a newer keyboard selection", () => {
  let frame, cursor = 0, reads = 0, formatted = 0;
  const slots = [];
  const hooks = {
    memo: (fn) => fn,
    useState(initial) {
      const i = cursor++;
      if (!(i in slots)) slots[i] = initial;
      return [slots[i], value => { slots[i] = value; }];
    },
    useRef(initial) { return slots[cursor++] ??= { current: initial }; },
    useMemo(fn, deps) {
      const i = cursor++;
      if (!slots[i] || deps.some((dep, j) => slots[i].deps[j] !== dep)) slots[i] = { deps, value: fn() };
      return slots[i].value;
    },
    useLayoutEffect() {},
  };
  const { PolarBarChart } = plots({
    require: name => name === "react" ? hooks : name === "react/jsx-runtime" ? require(name) : {},
    requestAnimationFrame(fn) { assert.equal(frame, undefined); frame = fn; return 0; },
    cancelAnimationFrame() { frame = undefined; },
  });
  const data = [1, 2, 3].map((errors, i) => ({ label: String(i), errors }));
  const chart = PolarBarChart({ data, series, tipExtra() { formatted++; return []; } });
  const svg = chart.props.children.props.children.find(child => child?.type === "svg");
  const layer = svg.props.children.find(child => child?.props?.describe);
  const start = cursor;
  const hit = () => {
    cursor = start;
    const children = layer.type(layer.props).props.children;
    return children.find(child => child?.props?.role === "slider").props;
  };
  const currentTarget = { getBoundingClientRect() { reads++; return { left: 10, top: 0, width: 300 }; } };
  const move = clientX => hit().onMouseMove({ currentTarget, clientX, clientY: 0 });
  const flush = () => { const fn = frame; frame = undefined; fn(); };
  const key = key => hit().onKeyDown({ currentTarget, key, preventDefault() {} });
  move(11); move(120); move(300);
  assert.equal(reads, 0);
  flush();
  assert.equal(reads, 1);
  assert.equal(hit()["aria-valuenow"], 3);
  const count = formatted;
  move(295); flush();
  assert.equal(hit()["aria-valuenow"], 3);
  assert.equal(formatted, count);
  move(15); key("ArrowLeft");
  assert.equal(frame, undefined);
  assert.equal(hit()["aria-valuetext"], "1 错误 2");
  key("Home"); assert.equal(hit()["aria-valuenow"], 1);
  key("End"); assert.equal(hit()["aria-valuenow"], 3);
  move(180); hit().onMouseLeave();
  assert.equal(frame, undefined);
});
