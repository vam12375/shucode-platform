import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import { runInNewContext } from "node:vm";
import ts from "typescript";

const page = (name, nextCursor = null) => ({ devices: [{ id: name, name }], nextCursor });

// 手动控制每个响应的顺序，包括取消后才返回的旧响应。
async function mount(drawer = false) {
  const source = await readFile(new URL(drawer ? "../src/pages/Org.tsx" : "../src/pages/Devices.tsx", import.meta.url), "utf8");
  const code = ts.transpileModule(source + (drawer ? "\nexport { UserDrawer };" : ""), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2022 },
  }).outputText;
  const calls = [], slots = [], effects = [];
  const api = (url, init, shared = false) => {
    const pending = Promise.withResolvers();
    const { pathname, searchParams } = new URL(url, "https://test.invalid");
    calls.push({ ...pending, ...init, path: pathname, params: searchParams, shared });
    return pending.promise;
  };
  let cursor = 0;
  const react = {
    lazy: (loader) => loader,
    Suspense: ({ children }) => children,
    useState(initial) {
      const i = cursor++;
      if (!(i in slots)) slots[i] = initial;
      return [slots[i], (value) => { slots[i] = typeof value === "function" ? value(slots[i]) : value; }];
    },
    useRef(initial) { return slots[cursor++] ??= { current: initial }; },
    useEffect(effect, deps) {
      const i = cursor++;
      if (slots[i] && deps.every((dep, j) => dep === slots[i].deps[j])) return;
      slots[i]?.cleanup?.();
      slots[i] = { deps };
      effects.push(() => { slots[i].cleanup = effect(); });
    },
  };
  const exports = {}, jsx = (type, props) => ({ type, props });
  runInNewContext(code, {
    exports, Error, URLSearchParams, AbortController, window: new EventTarget(),
    require(name) {
      if (name === "react") return react;
      if (name === "react/jsx-runtime") return { jsx, jsxs: jsx };
      if (name === "../api.js") return { api, sharedGet: (url, init) => api(url, init, true) };
      if (name === "../auth.js") return { useAuth: () => ({ teamId: "selected" }) };
      if (name === "../components/Feedback.js") return { confirmDialog: async () => ({ confirmed: true }), toastOk() {}, toastErr: assert.fail };
      if (name === "@shucode-platform/contracts/credits") return { MICRO_CREDITS_PER_CREDIT: 100_000_000, formatCreditsDisplay: String };
      if (name === "../time.js") return { formatShanghaiDate: String };
      return {};
    },
  });
  const props = { account: { id: "account", team: { teamId: "member-team" } }, teams: [], onClose() {} };
  function render() {
    cursor = 0;
    const tree = drawer ? exports.UserDrawer(props) : exports.DevicesPage();
    effects.splice(0).forEach((effect) => effect());
    return tree;
  }
  function flatten(node) {
    if (Array.isArray(node)) return node.flatMap(flatten);
    return node?.props ? [node, ...flatten(node.props.children)] : [node];
  }
  async function settle() {
    await new Promise(setImmediate);
    render();
    return flatten(render()).filter((value) => typeof value === "string").join("");
  }
  async function click(label) {
    const button = flatten(render()).find((node) => node?.type === "button" && node.props.children === label);
    assert.ok(button && !button.props.disabled, label);
    button.props.onClick();
    return settle();
  }
  render();
  return { calls, settle, click, unmount: () => slots.forEach((slot) => slot?.cleanup?.()) };
}

test("devices retry the failed read independently, preserve the page and refresh both after revocation", async () => {
  const { calls, settle, click, unmount } = await mount();
  const [first, stats] = calls;
  assert.equal(first.params.get("teamId"), "selected");
  assert.equal(stats.shared, true);
  stats.reject(new Error("stats failed"));
  first.resolve(page("first", "cursor+/="));
  assert.match(await settle(), /stats failed/);
  await click("重试统计");
  calls[2].resolve({ active: 2, total: 2 });
  assert.match(await settle(), /2 有效/);
  await click("下一页");
  calls[3].reject(new Error("page failed"));
  const failed = await settle();
  assert.match(failed, /first/);
  assert.match(failed, /page failed/);
  await click("重试清单");
  calls[4].resolve(page("second"));
  assert.match(await settle(), /second.*第 2 页/);
  await click("吊销");
  assert.equal(calls[5].method, "POST");
  calls[5].resolve();
  await settle();
  assert.deepEqual(calls.map((call) => call.path), [
    "/devices", "/devices/stats", "/devices/stats", "/devices", "/devices", "/devices/second/revoke", "/devices", "/devices/stats",
  ]);
  for (const i of [3, 4, 6]) assert.equal(calls[i].params.get("cursor"), "cursor+/=");
  unmount();
  assert.ok(calls[6].signal.aborted && calls[7].signal.aborted);
});

test("account drawer only reads the selected user's summary and appends devices on demand", async () => {
  const { calls, settle, click, unmount } = await mount(true);
  assert.equal(calls[0].path, "/usage/summary");
  assert.equal(calls[0].params.get("teamId"), "member-team");
  calls[0].resolve({ aggregates: [] });
  calls[1].resolve(page("first", "next"));
  await settle();
  await click("加载更多设备");
  calls[2].reject(new Error("page failed"));
  assert.match(await settle(), /first.*page failed/);
  await click("重试设备");
  calls[3].resolve(page("second"));
  const body = await settle();
  assert.match(body, /first.*second/);
  assert.doesNotMatch(body, /加载更多设备/);
  assert.ok(calls.every((call) => call.params.get("userId") === "account"));
  assert.deepEqual(calls.slice(1).map((call) => call.params.get("cursor")), [null, "next", "next"]);
  unmount();
});
