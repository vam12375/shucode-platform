import assert from "node:assert/strict";
import test from "node:test";
import { readFile } from "node:fs/promises";
import { runInNewContext } from "node:vm";
import ts from "typescript";

const source = await readFile(new URL("../src/pages/Tenant.tsx", import.meta.url), "utf8");
const compiled = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2022 },
}).outputText;
const snapshot = { teamId: "a", revision: 3, dailyBudgetCredits: "5.000000", monthlyBudgetCredits: "20.000000",
  allowedModelIds: ["paid-model"], availableModels: [], budgetAlertPercent: 80, rpmLimit: 5, tpmLimit: 0, concurrencyLimit: 2 };

function mount(api, initialSection = "policy") {
  const slots = [], effects = [];
  let cursor = 0, teamId = "a", section = initialSection;
  const jsx = (type, props) => ({ type, props });
  const same = (a, b) => a?.length === b?.length && b.every((value, i) => a[i] === value);
  const react = {
    useState(initial) {
      const i = cursor++;
      if (!(i in slots)) slots[i] = initial;
      return [slots[i], (value) => { slots[i] = typeof value === "function" ? value(slots[i]) : value; }];
    },
    useCallback(fn, deps) {
      const i = cursor++;
      if (!same(slots[i]?.deps, deps)) slots[i] = { fn, deps };
      return slots[i].fn;
    },
    useEffect(fn, deps) {
      const i = cursor++;
      if (same(slots[i]?.deps, deps)) return;
      const previous = slots[i];
      slots[i] = { deps };
      effects.push(() => { previous?.cleanup?.(); slots[i].cleanup = fn(); });
    },
  };
  const output = {};
  runInNewContext(compiled, {
    exports: output, Error, AbortController, require(name) {
      if (name === "react") return react;
      if (name === "react/jsx-runtime") return { jsx, jsxs: jsx };
      if (name === "../auth.js") return { useAuth: () => ({ teamId }) };
      if (name === "../api.js") return { api };
      if (name === "@shucode-platform/contracts/credits") return { formatCreditsDisplay: String };
      if (name === "../components/Feedback.js") return { toastOk() {} };
      return {};
    },
  });
  const render = () => {
    cursor = 0;
    const page = output.TenantPage({ section });
    effects.splice(0).forEach((run) => run());
    return page;
  };
  return { render, settle: async () => { await new Promise(setImmediate); return render(); },
    switchTeam(id) { teamId = id; }, switchSection(next) { section = next; } };
}

function nodes(tree, type) {
  if (!tree || typeof tree !== "object") return [];
  if (Array.isArray(tree)) return tree.flatMap(child => nodes(child, type));
  return [...(tree.type === type ? [tree] : []), ...nodes(tree.props?.children, type)];
}
const button = (tree, label) => nodes(tree, "button").find(node => node.props.children === label);
const submit = (tree) => nodes(tree, "form")[0].props.onSubmit({ preventDefault() {} });

test("slow policy load, failed sibling lookup and stale writes preserve the team limits and draft", async () => {
  const initial = Promise.withResolvers();
  let reads = 0, remote = snapshot;
  const writes = [];
  const ui = mount(async (path, options) => {
    if (path !== "/teams/a/policy") throw new Error("other resource unavailable");
    if (!options) return reads++ === 0 ? initial.promise : remote;
    const { expectedRevision, ...changes } = JSON.parse(options.body);
    writes.push({ expectedRevision, ...changes });
    if (expectedRevision !== remote.revision) throw Object.assign(new Error("stale"), { code: 409 });
    return { ...remote, ...changes, revision: expectedRevision + 1 };
  });
  ui.render();
  assert.equal(button(await ui.settle(), "保存消费策略"), undefined);
  initial.resolve(snapshot);
  let tree = await ui.settle();
  assert.equal(button(tree, "保存消费策略").props.disabled, true);
  nodes(tree, "input").find(input => input.props.value === "5.000000").props.onChange({ target: { value: "4" } });
  remote = { ...remote, revision: 4, rpmLimit: 10 };
  submit(ui.render());
  tree = await ui.settle();
  assert.deepEqual(writes, [{ expectedRevision: 3, dailyBudgetCredits: "4" }]);
  assert.equal(button(tree, "保存消费策略").props.disabled, true);
  assert.ok(nodes(tree, "input").some(input => input.props.value === "4"));
  button(tree, "读取最新版并保留本地修改").props.onClick();
  tree = await ui.settle();
  assert.ok(nodes(tree, "input").some(input => input.props.value === 10));
  submit(tree);
  await ui.settle();
  assert.deepEqual(writes[1], { expectedRevision: 4, dailyBudgetCredits: "4" });
});

test("late policy for the previous team cannot enable saves for the selected team", async () => {
  const a = Promise.withResolvers(), b = Promise.withResolvers();
  const ui = mount(async (path) => {
    if (path === "/teams/a/policy") return a.promise;
    if (path === "/teams/b/policy") return b.promise;
    throw new Error("other resource unavailable");
  });
  ui.render();
  ui.switchTeam("b");
  ui.render();
  a.resolve(snapshot);
  assert.equal(button(await ui.settle(), "保存消费策略"), undefined);
  b.resolve({ ...snapshot, teamId: "b" });
  assert.equal(button(await ui.settle(), "保存消费策略").props.disabled, true);
});

test("direct policy navigation loads the canvas revision and consecutive saves use the latest response", async () => {
  const pending = Promise.withResolvers();
  const reads = [], versions = [];
  const canvas = { teamId: "a", revision: 8, enabled: true, allowedOperations: ["add_node"] };
  const ui = mount(async (path, options) => {
    if (options?.method === "PUT") {
      assert.equal(path, "/teams/a/canvas-tool-policy");
      versions.push(options.headers["if-match"]);
      return { ...canvas, ...JSON.parse(options.body), revision: 8 + versions.length };
    }
    reads.push(path);
    return path === "/teams/a/policy" ? snapshot : pending.promise;
  });
  ui.render();
  let tree = await ui.settle();
  assert.deepEqual(reads.sort(), ["/teams/a/canvas-tool-policy", "/teams/a/policy"]);
  assert.equal(button(tree, "保存门道画布策略"), undefined);
  pending.resolve(canvas);
  tree = await ui.settle();
  for (const checked of [false, true]) {
    const toggle = nodes(tree, "input").find(input => input.props.type === "checkbox");
    assert.equal(toggle.props.checked, !checked);
    toggle.props.onChange({ target: { checked } });
    nodes(ui.render(), "form").at(-1).props.onSubmit({ preventDefault() {} });
    tree = await ui.settle();
  }
  assert.deepEqual(versions, ['"canvas-tool-8"', '"canvas-tool-9"']);
});

test("team overview reads budgets, while team settings does not fetch either policy", async () => {
  const reads = [];
  const ui = mount(async (path) => {
    reads.push(path);
    if (path === "/teams/a/policy") return snapshot;
    if (path === "/teams/a/notifications") return { notifications: [] };
    if (path === "/teams/a") return { team: { id: "a", name: "A" }, members: [] };
    throw new Error("unnecessary request");
  }, "team-settings");
  ui.render();
  await ui.settle();
  assert.deepEqual(reads, ["/teams/a"]);
  reads.length = 0;
  ui.switchSection("team");
  ui.render();
  const tree = await ui.settle();
  assert.deepEqual(reads.sort(), ["/teams/a", "/teams/a/notifications", "/teams/a/policy"]);
  const values = nodes(tree, "p").filter(node => node.props.className === "stat-value").map(node => node.props.children);
  assert.equal(values[0], "5 credit");
  assert.equal(values[1], "20 credit");
  assert.equal(values[2][0], 1);
});

test("白名单按 ID 筛选，勾选剪辑模型保留筛选外的原授权，只提交原有白名单字段", async () => {
  const writes = [];
  const ui = mount(async (path, options) => {
    if (path !== "/teams/a/policy") throw new Error("unavailable");
    if (options?.method === "PUT") writes.push(JSON.parse(options.body));
    return { ...snapshot, availableModels: [
      { modelId: "paid-model", displayName: "原模型" },
      { modelId: "editor-model", displayName: "文字模型" },
    ] };
  });
  ui.render();
  const tree = await ui.settle();
  const search = nodes(tree,"input").find(el => el.props.type==="search");
  search.props.onChange({target:{value:"EDITOR"}});
  const options = nodes(ui.render(),"input").filter(el => el.props.type==="checkbox");
  assert.equal(options.length,1);
  options[0].props.onChange({target:{checked:true}});
  submit(ui.render());
  await ui.settle();
  assert.deepEqual(writes, [{expectedRevision:3,allowedModelIds:["paid-model","editor-model"]}]);
});

const text = node => !node ? "" : Array.isArray(node) ? node.map(text).join("") :
  typeof node === "object" ? text(node.props?.children) : String(node);

test("MG 创作与剪辑共用团队授权，空白名单允许全部，筛选显示服务端确认的候选", async () => {
  const ui = mount(async (path) => {
    if (path !== "/teams/a/policy") throw new Error("unavailable");
    return { ...snapshot, availableModels: [
      {modelId:"paid-model",displayName:"普通模型",editing:{available:false,reasoningLevels:[],unavailableReason:"tool_call_required"}},
      {modelId:"editor",displayName:"文字",editing:{available:true,reasoningLevels:["low","medium"]}},
      {modelId:"image",displayName:"媒体"},
    ] };
  });
  ui.render();
  let tree = await ui.settle();
  assert.match(text(tree), /缺少原生工具调用/);
  assert.match(text(tree), /思考强度 · 低 \/ 中/);
  assert.match(text(tree), /MG 创作与剪辑 Agent 授权 0 \/ 1/);
  assert.match(text(tree), /待勾选/);
  assert.match(text(tree), /请勾选.*保存/);
  nodes(tree, "input").find(el=>el.props.checked).props.onChange({target:{checked:false}});
  tree = ui.render();
  assert.match(text(tree), /MG 创作与剪辑 Agent 授权 1 \/ 1/);
  assert.doesNotMatch(text(tree), /待勾选|请勾选/);
  assert.match(text(tree), /保存后团队将能使用全部/);
  button(tree,"仅看支持的模型").props.onClick();
  tree = ui.render();
  assert.equal(nodes(tree,"input").filter(el=>el.props.type==="checkbox").length,1);
  assert.match(text(tree),/文字/);
});

test("区分候选能力不足和白名单未授权，保留配置排查提示", async () => {
  const ui = mount(async path => {
    if (path !== "/teams/a/policy") throw new Error("unavailable");
    return { ...snapshot, availableModels: [
      {modelId:"paid-model", displayName:"甲", editing:{available:false,reasoningLevels:[],unavailableReason:"model_config_invalid"}},
      {modelId:"offline", displayName:"乙", editing:{available:false,reasoningLevels:["high"],unavailableReason:"upstream_unavailable"}},
    ] };
  });
  ui.render();
  const tree = await ui.settle();
  assert.match(text(tree), /请联系平台管理员/);
  assert.match(text(tree), /文字输入输出和思考档位/);
  assert.match(text(tree), /供应商和路由/);
  assert.doesNotMatch(text(tree), /请勾选|思考强度 · 高/);
  assert.ok(button(tree, "仅看支持的模型").props.disabled);
});

test("旧目录和媒体不推断能力，支持工具但无公开档位时跟随模型", async () => {
  for (const editing of [undefined, {available:true, reasoningLevels:[]}]) {
    const ui = mount(async path => {
      if (path !== "/teams/a/policy") throw new Error("unavailable");
      return { ...snapshot, availableModels: [
        {modelId:"paid-model", displayName:"甲", editing}, {modelId:"image",displayName:"媒体"},
      ] };
    });
    ui.render();
    const tree = await ui.settle();
    if (editing) {
      assert.match(text(tree), /思考强度跟随模型/);
      assert.match(text(tree), /MG 创作与剪辑 Agent 授权 1 \/ 1/);
    } else {
      assert.doesNotMatch(text(tree), /请联系平台管理员|Agent 授权|思考强度/);
    }
  }
});
