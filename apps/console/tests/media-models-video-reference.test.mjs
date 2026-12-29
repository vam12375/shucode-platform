import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { runInNewContext } from "node:vm";
import * as credits from "@shucode-platform/contracts/credits";
import * as happyWanPresets from "../src/tokon-happywan.ts";
import ts from "typescript";

const source = await readFile(new URL("../src/pages/MediaModels.tsx", import.meta.url), "utf8");
const compiled = ts.transpileModule(source, {
  compilerOptions: {
    module: ts.ModuleKind.CommonJS,
    jsx: ts.JsxEmit.ReactJSX,
    target: ts.ScriptTarget.ES2022,
  },
}).outputText;
const output = {};
runInNewContext(compiled, {
  exports: output,
  require(name) {
    if (name === "@shucode-platform/contracts/credits") return credits;
    if (name === "../tokon-happywan.js") return happyWanPresets;
    if (name === "react") return { memo: (fn) => fn, useCallback() {}, useEffect() {}, useMemo: (fn) => fn(), useState() {} };
    if (name === "react/jsx-runtime") return { jsx() {}, jsxs() {} };
    if (name === "../api.js") return { api() {} };
    if (name === "../components/Feedback.js") return { toastErr() {}, toastOk() {} };
    if (name === "../components/Select.js") return { Select: "Select" };
    if (name === "../components/StatusChip.js") return { Chip: "Chip", Notice: "Notice" };
    if (name === "./BatchAudio.js") return { BatchAudio: "BatchAudio" };
    if (name === "./MediaReconciliation.js") return { MediaReconciliation: "MediaReconciliation" };
    if (name === "./ReferencePricing.js") return { ReferencePricing: "ReferencePricing" };
    if (name === "./SourceParserStatus.js") return { SourceParserStatus: "SourceParserStatus" };
    // 图标只做视觉强化：VM 测试按空组件桩渲染，不引入真实 SVG 输出。
    if (name === "lucide-react") return new Proxy({}, { get: () => () => null });
    if (name === "../components/Icon.js") return { Glyph: () => null, PageTitle: (props) => props.children };
    throw new Error(`Unexpected import ${name}`);
  },
});

const provider = { id: "ark", name: "Ark", baseUrl: "https://ark.example", enabled: true };
const model = {
  id: "video-model-720p",
  name: "Video model 720p",
  kind: "video",
  providerId: provider.id,
  upstreamModel: "upstream-video-model",
  adapter: "ark",
  resolutions: ["720p"],
  durations: [4, 5],
  costMicro: 20_000_000,
  generateAudio: false,
  priceMicro: 30_000_000,
  priceVersion: "v1",
};
const capability = {
  maxDurationSeconds: 15,
  maxImages: 3,
  costMicro: 12_500_000,
  priceMicro: 25_000_000,
  tokenCostMicroPerMillion: 1_400_000_000,
  tokenPriceMicroPerMillion: 2_000_000_000,
};
const validDraft = () => ({
  ...output.toDraft({ ...model, minDuration: 4, maxDuration: 5, videoReference: capability }),
  familyId: "family-test",
  videoReference: {
    enabled: true,
    maxDurationSeconds: "15",
    maxImages: "3",
    maxAudioSeconds: "0",
    tokenCostCredits: "14",
    tokenPriceCredits: "20",
  },
});

test("reference audio limit round trips only when enabled and bounded by the clip limit", () => {
  const draft = validDraft();
  draft.videoReference.maxAudioSeconds = "15";
  const saved = output.toApiModel(draft);
  assert.equal(saved.videoReference.maxAudioSeconds, 15);
  assert.equal(output.toDraft(saved).videoReference.maxAudioSeconds, "15");

  // 0 表示不发送参考音频，不能写成显式字段。
  draft.videoReference.maxAudioSeconds = "0";
  assert.equal(output.toApiModel(draft).videoReference.maxAudioSeconds, undefined);

  for (const invalid of ["1", "16", "-1", "2.5"]) {
    draft.videoReference.maxAudioSeconds = invalid;
    assert.match(
      output.validateDrafts([draft], [provider]),
      /参考音频上限/,
      `expected ${invalid} to be rejected`,
    );
  }
});

test("editing media prices and JSON round trips retain the root display name", () => {
  const draft = output.toDraft({ ...model, displayName: "门道视频" });
  assert.equal(draft.displayName, "门道视频");
  const saved = output.toApiModel({ ...draft, priceCredits: "0.5" });
  assert.equal(saved.displayName, "门道视频");
  assert.equal(output.toApiModel(output.draftsFromJson(JSON.stringify([saved]))[0]).displayName, "门道视频");
});

test("Tokon Seedream Pro preserves group billing through edits and JSON round trips", () => {
  const group50 = { id: "tokon-50", name: "Tokon 7折Seedream", baseUrl: "https://tokon.tech/v1", enabled: false };
  const group55 = { ...group50, id: "tokon-55", name: "Tokon 8.5折Seedream 5.5" };
  const pro = {
    id: "tokon-seedream-5.0-pro",
    name: "Tokon Seedream 5.0 Pro",
    kind: "image",
    adapter: "ark",
    providerId: group50.id,
    upstreamModel: "doubao-seedream-5-0-pro-260628",
    tokonSeedream: true,
    resolutions: ["1K", "1.5K", "2K"],
    generateAudio: false,
    priceVersion: "v1",
    priceMicro: 78_000_000,
    costMicro: 54_600_000,
    imagePricing: {
      freeInputs: 1,
      inputPriceMicro: 2_000_000,
      inputCostMicro: 1_400_000,
      outputTiers: [
        { maxPixels: 2_610_000, priceMicro: 30_000_000, costMicro: 21_000_000 },
        { maxPixels: 8_300_000, priceMicro: 60_000_000, costMicro: 42_000_000 },
      ],
    },
  };
  const draft = output.toDraft(pro);
  assert.equal(output.validateDrafts([draft], [group50, group55]), null);
  assert.match(output.validateDrafts([{ ...draft, providerId: group55.id }], [group50, group55]), /对应的 Tokon Seedream 分组/);
  assert.deepEqual(JSON.parse(JSON.stringify(output.toApiModel(draft))), pro);
  const imported = output.draftsFromJson(JSON.stringify([pro]))[0];
  assert.deepEqual(JSON.parse(JSON.stringify(output.toApiModel(imported))), pro);

  imported.imagePricing.inputPriceCredits = "0.03";
  assert.equal(output.toApiModel(imported).priceMicro, 87_000_000);
  assert.equal(output.toApiModel(imported).imagePricing.freeInputs, 1);
});

test("legacy sparse duration lists retain their saved semantics on load and JSON round trip", () => {
  const legacy = { ...model, durations: [4, 5, 10, 15] };
  const draft = output.toDraft(legacy);
  assert.equal(draft.minDuration, "4");
  assert.equal(draft.maxDuration, "15");
  const saved = output.toApiModel({ ...draft, priceCredits: "0.5" });
  assert.deepEqual(Array.from(saved.durations), [4, 5, 10, 15]);
  assert.equal(saved.minDuration, undefined);
  assert.equal(saved.maxDuration, undefined);

  const imported = output.draftsFromJson(JSON.stringify([saved]))[0];
  assert.deepEqual(Array.from(output.toApiModel(imported).durations), [4, 5, 10, 15]);

  const ranged = output.toDraft({ ...model, minDuration: 4, maxDuration: 15 });
  const rangeModel = output.toApiModel(ranged);
  assert.equal(rangeModel.minDuration, 4);
  assert.equal(rangeModel.maxDuration, 15);
  assert.equal(rangeModel.durations, undefined);
});

test("Seedance legacy duration lists are normalized to the continuous 4–15 second range", () => {
  const seedance = {
    ...model,
    upstreamModel: "doubao-seedance-2-0-mini-260615",
    durations: [4, 5, 10, 15],
  };
  const draft = output.toDraft(seedance);
  assert.equal(draft.minDuration, "4");
  assert.equal(draft.maxDuration, "15");
  assert.equal(draft.legacyDurations, undefined);
  const saved = output.toApiModel(draft);
  assert.equal(saved.durations, undefined);
  assert.equal(saved.minDuration, 4);
  assert.equal(saved.maxDuration, 15);

  const imported = output.draftsFromJson(JSON.stringify([seedance]))[0];
  assert.equal(imported.legacyDurations, undefined);
  assert.equal(imported.minDuration, "4");
  assert.equal(imported.maxDuration, "15");
});

test("video reference keeps shared token rates and mirrors legacy per-second prices", () => {
  const imported = output.draftsFromJson(
    JSON.stringify([{ ...model, videoReference: capability }]),
  )[0];
  const saved = output.toApiModel(imported);
  assert.deepEqual(Array.from(saved.durations), [4, 5]);
  assert.equal(saved.minDuration, undefined);
  assert.equal(saved.maxDuration, undefined);
  assert.deepEqual(JSON.parse(JSON.stringify(saved.videoReference)), {
    maxDurationSeconds: 15,
    maxImages: 3,
    // 旧按秒口径跟随档位主价格，不再单独维护。
    costMicro: 20_000_000,
    priceMicro: 30_000_000,
    tokenCostMicroPerMillion: 1_400_000_000,
    tokenPriceMicroPerMillion: 2_000_000_000,
  });

  const draft = output.toDraft({ ...model, videoReference: capability });
  assert.deepEqual(JSON.parse(JSON.stringify(draft.videoReference)), {
    enabled: true,
    maxDurationSeconds: "15",
    maxImages: "3",
    tokenCostCredits: "14",
    tokenPriceCredits: "20",
  });
});

test("models without reference capability stay absent from catalog JSON", () => {
  const draft = output.toDraft(model);
  assert.equal(draft.videoReference, undefined);
  assert.equal("videoReference" in output.toApiModel(draft), false);
});

test("duration range and token rates are validated before save", () => {
  assert.equal(output.validateDrafts([validDraft()], [provider]), null);

  for (const [patch, message] of [
    [{ maxDurationSeconds: "0" }, /1–90 秒/],
    [{ maxDurationSeconds: "91" }, /1–90 秒/],
    [{ maxDurationSeconds: "1.5" }, /1–90 秒/],
    [{ maxImages: "0" }, /1–8 张/],
    [{ maxImages: "9" }, /1–8 张/],
    [{ maxImages: "2.5" }, /1–8 张/],
    [{ tokenCostCredits: "1.000000001" }, /token 成本 格式/],
    [{ tokenPriceCredits: "-1" }, /token 售价/],
  ]) {
    const draft = validDraft();
    draft.videoReference = { ...draft.videoReference, ...patch };
    assert.match(output.validateDrafts([draft], [provider]), message);
  }

  for (const [patch, message] of [
    [{ minDuration: "1" }, /2–30 秒/],
    [{ maxDuration: "31" }, /2–30 秒/],
    [{ minDuration: "10", maxDuration: "9" }, /起始不大于结束/],
    [{ minDuration: "4.5" }, /整数秒/],
  ]) {
    const draft = validDraft();
    Object.assign(draft, patch);
    assert.match(output.validateDrafts([draft], [provider]), message);
  }
});

test("video reference execution segment limit accepts 30 and rejects 31", () => {
  const atLimit = validDraft();
  atLimit.videoReference.maxSegments = "30";
  assert.equal(output.validateDrafts([atLimit], [provider]), null);
  const saved = output.toApiModel(atLimit);
  assert.equal(saved.videoReference.maxSegments, 30);
  assert.equal(output.toDraft(saved).videoReference.maxSegments, "30");

  const overLimit = validDraft();
  overLimit.videoReference.maxSegments = "31";
  assert.match(output.validateDrafts([overLimit], [provider]), /视频参考执行段上限必须为 1–30 段/);
  assert.throws(
    () => output.draftsFromJson(JSON.stringify([{ ...model, videoReference: { ...capability, maxSegments: 31 } }])),
    /字段不完整/,
  );
});

test("JSON rejects incomplete capability records and image models cannot enable it", () => {
  assert.throws(
    () =>
      output.draftsFromJson(
        JSON.stringify([{ ...model, videoReference: { maxDurationSeconds: 15 } }]),
      ),
    /字段不完整/,
  );
  assert.throws(
    () =>
      output.draftsFromJson(
        JSON.stringify([{ ...model, videoReference: { ...capability, maxImages: 1.5 } }]),
      ),
    /字段不完整/,
  );
  const image = { ...validDraft(), kind: "image", resolutions: [] };
  assert.match(output.validateDrafts([image], [provider]), /只有视频模型/);
});

test("one card groups all tiers of the same upstream model", () => {
  const drafts = [
    { ...validDraft(), familyId: "" },
    {
      ...validDraft(),
      familyId: "",
      id: "video-model-480p",
      name: "Video model 480p",
      resolutions: ["480p"],
      priceVersion: "v1",
    },
  ];
  const grouped = output.assignFamilyIds(drafts);
  assert.equal(grouped[0].familyId, grouped[1].familyId);
  const families = output.groupFamilies(grouped);
  assert.equal(families.length, 1);
  assert.deepEqual([...families[0].indexes], [0, 1]);
  assert.equal(output.familyNameOf(grouped[0]), "Video model");

  const other = output.assignFamilyIds([
    { ...validDraft(), familyId: "", upstreamModel: "another-upstream" },
  ]);
  assert.notEqual(other[0].familyId, grouped[0].familyId);
});

test("shared configuration must stay identical across tiers of one card", () => {
  const drafts = [
    { ...validDraft(), familyId: "same", id: "a" },
    { ...validDraft(), familyId: "same", id: "b", priceVersion: "v2" },
  ];
  assert.match(output.validateDrafts(drafts, [provider]), /共享配置不一致/);
});

async function mountModels(
  models,
  providers = [provider],
  catalogHeaders = (options) => ({ ETag: options ? '"catalog-2"' : '"catalog-1"' }),
) {
  const states = new Map();
  const effects = [];
  const calls = [];
  let context;
  let mutationError;
  const jsx = (type, props) => ({ type, props });
  const page = {};
  runInNewContext(compiled, {
    exports: page,
    URL,
    require(name) {
      if (name === "@shucode-platform/contracts/credits") return credits;
      if (name === "../tokon-happywan.js") return happyWanPresets;
      if (name === "react/jsx-runtime") return { jsx, jsxs: jsx };
      if (name === "react") return {
        useState(initial) {
          const state = context;
          const index = state.cursor++;
          if (!(index in state.slots)) state.slots[index] = initial;
          return [state.slots[index], (value) => {
            state.slots[index] = typeof value === "function" ? value(state.slots[index]) : value;
          }];
        },
        memo: (fn) => fn,
        useCallback(callback) { return callback; },
        useMemo(factory) { return factory(); },
        useEffect(effect) {
          const index = context.cursor++;
          if (!(index in context.slots)) {
            context.slots[index] = true;
            effects.push(effect);
          }
        },
      };
      if (name === "../api.js") return { api: async (path, options) => {
        calls.push({ path, options });
        if (path === "/providers") return { providers };
        if (path.includes("/models?")) return { models: ["fixture-video"] };
        throw new Error("Unexpected API request " + path);
      }, apiWithResponse: async (path, options) => {
        calls.push({ path, options });
        if (options && mutationError) throw mutationError;
        return { data: options ? JSON.parse(options.body) : models,
          response: { headers: new Headers(catalogHeaders(options)) } };
      } };
      if (name === "../components/Feedback.js") return { toastErr() {}, toastOk() {} };
      if (name === "../components/Select.js") return { Select: "Select" };
      if (name === "../components/StatusChip.js") return { Chip: "Chip", Notice: "Notice" };
      if (name === "./BatchAudio.js") return { BatchAudio: "BatchAudio" };
      if (name === "./MediaReconciliation.js") return { MediaReconciliation: "MediaReconciliation" };
      if (name === "./ReferencePricing.js") return { ReferencePricing: "ReferencePricing" };
      if (name === "./SourceParserStatus.js") return { SourceParserStatus: "SourceParserStatus" };
      // 图标只做视觉强化：VM 测试按空组件桩渲染，不引入真实 SVG 输出。
      if (name === "lucide-react") return new Proxy({}, { get: () => () => null });
      if (name === "../components/Icon.js") return { Glyph: () => null, PageTitle: (props) => props.children };
      throw new Error(`Unexpected import ${name}`);
    },
  });
  function expand(node) {
    if (Array.isArray(node)) return node.map(expand);
    if (!node || typeof node !== "object") return node;
    if (typeof node.type === "function") {
      if (!states.has(node.type)) states.set(node.type, { slots: [], cursor: 0 });
      context = states.get(node.type);
      context.cursor = 0;
      return expand(node.type(node.props));
    }
    return { ...node, props: { ...node.props, children: expand(node.props?.children) } };
  }
  function render() {
    const tree = expand(jsx(page.MediaModelsPage, {}));
    effects.splice(0).forEach((effect) => effect());
    return tree;
  }
  render();
  await new Promise(setImmediate);
  return {
    render,
    calls,
    failSave(error) { mutationError = error; },
    async settle() { await new Promise(setImmediate); return render(); },
  };
}

// 预设入口默认收起在「从预设添加」下：展开后点选具体预设，返回新一帧。
// 单卡目录在挂载时即展开，因此预设按钮可直接命中。
function clickPreset(f, label, tree) {
  const open = nodes(tree ?? f.render(), (node) => node.type === "button" && nodeText(node) === "从预设添加")[0];
  if (open) {
    open.props.onClick();
    tree = f.render();
  }
  const preset = nodes(tree ?? f.render(), (node) => node.type === "button" && nodeText(node) === label)[0];
  assert.ok(preset, `${label} preset action is available`);
  preset.props.onClick();
  return f.render();
}

function nodes(tree, predicate) {
  if (Array.isArray(tree)) return tree.flatMap((node) => nodes(node, predicate));
  if (!tree || typeof tree !== "object") return [];
  return [...(predicate(tree) ? [tree] : []), ...nodes(tree.props?.children, predicate)];
}

function nodeText(tree) {
  if (Array.isArray(tree)) return tree.map(nodeText).join("");
  if (!tree || typeof tree !== "object") return tree ?? "";
  return (tree.type === "Notice" ? tree.props.k ?? "" : "") + nodeText(tree.props?.children);
}

test("media switches save every tier of the selected card and can re-enable a model", async () => {
  const f = await mountModels([
    model,
    { ...model, id: "video-model-480p", name: "Video model 480p", resolutions: ["480p"], priceMicro: 40_000_000 },
    { ...model, id: "image-model", name: "Image model", kind: "image", resolutions: [], enabled: false },
  ]);
  const getSwitch = (tree, name) => nodes(tree, (node) => node.props?.role === "switch" && node.props["aria-label"] === `启用 ${name}`)[0];
  let tree = f.render();
  assert.equal(getSwitch(tree, "Video model").props.checked, true);
  assert.equal(getSwitch(tree, "Image model").props.checked, false);
  getSwitch(tree, "Video model").props.onChange({ target: { checked: false } });
  getSwitch(tree, "Image model").props.onChange({ target: { checked: true } });
  tree = f.render();
  assert.match(nodeText(tree), /有未保存修改/);
  assert.equal(f.calls.filter((call) => call.options).length, 0);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();

  const payload = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.deepEqual(payload.map(({ id, enabled, priceMicro }) => [id, enabled, priceMicro]), [
    ["video-model-720p", false, 30_000_000],
    ["video-model-480p", false, 40_000_000],
    ["image-model", true, 30_000_000],
  ]);
  assert.equal(getSwitch(tree, "Video model").props.checked, false);
  assert.equal(getSwitch(tree, "Image model").props.checked, true);
  assert.match(nodeText(tree), /已停用/);
  assert.match(nodeText(tree), /配置已同步/);
});

test("bulk editing preserves media enablement and detects inconsistent tiers", () => {
  const drafts = output.assignFamilyIds(output.draftsFromJson(JSON.stringify([
    model,
    { ...model, id: "video-model-480p", name: "Video model 480p", resolutions: ["480p"], enabled: false },
  ])));
  assert.equal(output.toApiModel(drafts[0]).enabled, undefined);
  assert.equal(output.toApiModel(drafts[1]).enabled, false);
  assert.match(output.validateDrafts(drafts, [provider]), /启用状态/);
  assert.equal(output.validateDrafts([{ ...drafts[0], enabled: true }, { ...drafts[1], enabled: undefined }], [provider]), null);
  assert.throws(() => output.draftsFromJson(JSON.stringify([{ ...model, enabled: "false" }])), /enabled 必须是布尔值/);
});

test("legacy duration conversion requires an explicit action then the ordinary save", async () => {
  const f = await mountModels([
    { ...model, durations: [4, 5, 10, 15] },
    { ...model, id: "video-model-480p", name: "Video model 480p", resolutions: ["480p"], durations: [4, 5, 10, 15] },
  ]);
  let tree = f.render();
  assert.match(nodeText(tree), /旧枚举/);
  assert.match(nodeText(tree), /4、5、10、15 秒/);
  assert.equal(nodes(tree, (node) => node.props?.type === "range").length, 0);
  assert.equal(nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.disabled, true);

  const conversion = nodes(tree, (node) => node.type === "button" && /转换为连续区间 4–15 秒/.test(nodeText(node)))[0];
  assert.ok(conversion, "the saved enum must expose an explicit conversion action");
  conversion.props.onClick();
  tree = f.render();
  assert.equal(f.calls.filter((call) => call.options).length, 0);
  assert.match(nodeText(tree), /有未保存修改/);
  const save = nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0];
  assert.equal(save.props.disabled, false);
  save.props.onClick();
  tree = await f.settle();
  assert.equal(f.calls.find((call) => call.options).options.headers["If-Match"], '"catalog-1"');
  const payload = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.equal(payload.length, 2);
  for (const tier of payload) {
    assert.equal(tier.minDuration, 4);
    assert.equal(tier.maxDuration, 15);
    assert.equal(tier.durations, undefined);
  }
  assert.match(nodeText(tree), /配置已同步/);
  assert.equal(nodes(tree, (node) => node.props?.type === "range").length, 1);
});

test("loading JSON or saving another field does not convert a legacy catalog", async () => {
  const f = await mountModels([{ ...model, durations: [4, 5, 10, 15] }]);
  let tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "JSON 批量编辑")[0].props.onClick();
  tree = f.render();
  const json = nodes(tree, (node) => node.type === "textarea" && node.props["aria-label"] === "媒体模型 JSON")[0];
  assert.deepEqual(JSON.parse(json.props.value)[0].durations, [4, 5, 10, 15]);
  assert.equal(JSON.parse(json.props.value)[0].minDuration, undefined);
  nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价"))[0].props.onChange({ target: { value: "0.5" } });
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const payload = JSON.parse(f.calls.find((call) => call.options).options.body)[0];
  assert.deepEqual(payload.durations, [4, 5, 10, 15]);
  assert.equal(payload.minDuration, undefined);
  assert.equal(payload.priceMicro, 50_000_000);
});

test("failed duration conversion save remains dirty and can be discarded", async () => {
  const f = await mountModels([{ ...model, durations: [4, 5, 10, 15] }]);
  let tree = f.render();
  nodes(tree, (node) => node.type === "button" && /转换为连续区间 4–15 秒/.test(nodeText(node)))[0].props.onClick();
  tree = f.render();
  f.failSave(new Error("save failed"));
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();
  assert.match(nodeText(tree), /有未保存修改/);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "放弃修改")[0].props.onClick();
  tree = await f.settle();
  assert.match(nodeText(tree), /旧枚举/);
  assert.equal(nodes(tree, (node) => node.props?.type === "range").length, 0);
});

test("two catalog saves use the application version even when the proxy weakens ETag", async () => {
  let version = 1;
  const f = await mountModels([model], [provider], (options) => {
    if (options?.method === "PUT") version++;
    return { "X-Media-Catalog-Version": `"catalog-${version}"`, ETag: `W/"catalog-${version}"` };
  });
  let tree = f.render();
  for (const value of ["1.36", "3.39"]) {
    nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价"))[0].props.onChange({ target: { value } });
    tree = f.render();
    const save = nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0];
    assert.equal(save.props.disabled, false);
    save.props.onClick();
    tree = await f.settle();
    assert.match(nodeText(tree), /配置已同步/);
  }
  const saves = f.calls.filter((call) => call.options?.method === "PUT");
  assert.deepEqual(saves.map((call) => call.options.headers["If-Match"]), ['"catalog-1"', '"catalog-2"']);
});

test("a stale catalog keeps the local draft and blocks another whole-catalog write until reloaded", async () => {
  const f = await mountModels([{ ...model, durations: [4, 5, 10, 15] }]);
  const findButton = (tree, name) => nodes(tree, (node) => node.type === "button" && nodeText(node) === name)[0];
  nodes(f.render(), (node) => node.type === "button" && /转换为连续区间 4–15 秒/.test(nodeText(node)))[0].props.onClick();
  f.failSave(Object.assign(new Error("目录已更新"), { code: 409 }));
  findButton(f.render(), "保存配置").props.onClick();
  const conflicted = await f.settle();
  assert.match(nodeText(conflicted), /本地草稿已保留/);
  assert.ok(nodes(conflicted, (node) => node.props?.type === "range").length > 0);
  assert.equal(findButton(conflicted, "保存配置").props.disabled, true);
  findButton(conflicted, "保存配置").props.onClick();
  assert.equal(f.calls.filter((call) => call.options?.method === "PUT").length, 1);
});

test("mixed shared fields are named and explicitly repaired without changing tier identities or prices", async () => {
  const f = await mountModels([
    { ...model, durations: undefined, minDuration: 4, maxDuration: 15 },
    { ...model, id: "video-model-480p", name: "Video model 480p", resolutions: ["480p"], durations: undefined, minDuration: 4, maxDuration: 15, priceVersion: "v2", generateAudio: true, costMicro: 40_000_000, priceMicro: 60_000_000 },
  ]);
  let tree = f.render();
  assert.match(nodeText(tree), /共享配置冲突/);
  assert.match(nodeText(tree), /价格版本、原生音频/);
  nodes(tree, (node) => node.props?.["aria-label"] === "模型 Video model 最小时长")[0].props.onChange({ target: { value: "4" } });
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();
  assert.equal(f.calls.filter((call) => call.options).length, 0);
  assert.match(nodeText(tree), /价格版本、原生音频/);

  const repair = nodes(tree, (node) => node.type === "button" && nodeText(node) === "将当前卡片配置应用到所有档位")[0];
  assert.ok(repair);
  repair.props.onClick();
  tree = f.render();
  assert.doesNotMatch(nodeText(tree), /共享配置冲突/);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const payload = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.deepEqual(payload.map((tier) => [tier.id, tier.resolutions, tier.costMicro, tier.priceMicro]), [
    ["video-model-720p", ["720p"], 20_000_000, 30_000_000],
    ["video-model-480p", ["480p"], 40_000_000, 60_000_000],
  ]);
  assert.ok(payload.every((tier) => tier.priceVersion === "v1" && tier.generateAudio === false && tier.minDuration === 4 && tier.maxDuration === 15));
});

test("repair identifies duration semantics and video reference conflicts", () => {
  const first = validDraft();
  const second = { ...first, id: "other", legacyDurations: [4, 5], videoReference: { ...first.videoReference, maxImages: "5", tokenPriceCredits: "25" } };
  const problem = output.validateDrafts([first, second], [provider]);
  assert.match(problem, /时长能力/);
  assert.match(problem, /视频参考图上限/);
  assert.match(problem, /视频参考 token 售价/);
});

test("adding preset tiers inherits the existing family shared configuration", async () => {
  const f = await mountModels([{
    ...model,
    id: "seedance-2.0-mini-480p",
    name: "Seedance 2.0 mini 480p",
    upstreamModel: "doubao-seedance-2-0-mini-260615",
    resolutions: ["480p"],
    durations: [4, 5, 10, 15],
    priceVersion: "custom-version",
    enabled: false,
    videoReference: capability,
  }]);
  let tree = clickPreset(f, "Seedance 2.0");
  for (const input of nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价") && node.props.value === "")) {
    input.props.onChange({ target: { value: "0.5" } });
  }
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "JSON 批量编辑")[0].props.onClick();
  tree = f.render();
  const text = nodes(tree, (node) => node.type === "textarea" && node.props["aria-label"] === "媒体模型 JSON")[0].props.value;
  const added = JSON.parse(text).find((tier) => tier.id === "seedance-2.0-mini-720p");
  assert.equal(added.priceVersion, "custom-version");
  assert.equal(added.enabled, false);
  assert.equal(added.generateAudio, false);
  assert.equal(added.durations, undefined);
  assert.equal(added.minDuration, 4);
  assert.equal(added.maxDuration, 15);
  assert.equal(added.videoReference.maxImages, capability.maxImages);
  assert.equal(added.videoReference.tokenPriceMicroPerMillion, capability.tokenPriceMicroPerMillion);
});

test("platform aspect ratios are shown as read-only capabilities and never saved as configuration", async () => {
  const ratios = ["auto", "16:9", "4:3", "1:1", "3:4", "9:16", "21:9"];
  const f = await mountModels([{ ...model, aspectRatios: ratios }]);
  let tree = f.render();
  const readout = nodes(tree, (node) => node.props?.["aria-label"] === "模型 Video model 平台支持比例")[0];
  assert.equal(nodeText(readout), "智能 / 16:9 / 4:3 / 1:1 / 3:4 / 9:16 / 21:9");
  nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价"))[0].props.onChange({ target: { value: "0.5" } });
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const payload = JSON.parse(f.calls.find((call) => call.options).options.body)[0];
  assert.equal(payload.aspectRatios, undefined);
  assert.equal(payload.supportedAspectRatios, undefined);

  const changed = await mountModels([{ ...model, aspectRatios: ratios }]);
  tree = changed.render();
  nodes(tree, (node) => node.props?.["aria-label"] === "模型 Video model 上游模型")[0].props.onChange({ target: { value: "unknown" } });
  tree = changed.render();
  assert.match(nodeText(tree), /保存后由平台同步支持比例/);
  assert.doesNotMatch(nodeText(nodes(tree, (node) => node.props?.["aria-label"] === "模型 Video model 平台支持比例")[0]), /21:9/);
});

const toapisModel = () => ({
  ...model, id: "toapis-seedance-2-mini-720p", name: "ToAPIs Seedance 2.0 mini 720p",
  adapter: "toapis", upstreamModel: "seedance-2-mini", durations: undefined,
  minDuration: 4, maxDuration: 15,
  videoReference: { ...capability, maxImages: 8, tokenCostMicroPerMillion: 0, tokenPriceMicroPerMillion: 0 },
});

test("ToAPIs adapter survives load, JSON and save while legacy models default to Ark", () => {
  const original = toapisModel();
  const draft = output.toDraft(original);
  assert.equal(draft.adapter, "toapis");
  const imported = output.draftsFromJson(JSON.stringify([output.toApiModel(draft)]))[0];
  assert.equal(output.toApiModel(imported).adapter, "toapis");
  const legacy = { ...model };
  delete legacy.adapter;
  assert.equal(output.toApiModel(output.toDraft(legacy)).adapter, "ark");
  assert.equal(output.toApiModel(output.draftsFromJson(JSON.stringify([legacy]))[0]).adapter, "ark");
  assert.equal(output.validateDrafts([draft], [provider]), null);
});

test("different media adapters never merge into one model family", () => {
  const draft = output.toDraft(toapisModel());
  const groups = output.assignFamilyIds([draft, { ...draft, id: "ark-alias", adapter: "ark" }]);
  assert.equal(output.groupFamilies(groups).length, 2);
});

test("ToAPIs validation rejects unsupported capabilities and token billing", () => {
  const draft = output.toDraft(toapisModel());
  for (const patch of [
    { adapter: "unknown" }, { kind: "image" }, { upstreamModel: "seedance-3" },
    { resolutions: ["1080p"] }, { minDuration: "3" }, { maxDuration: "16" },
    { legacyDurations: [4, 16] },
    { videoReference: { ...draft.videoReference, maxDurationSeconds: "16" } },
    { videoReference: { ...draft.videoReference, tokenCostCredits: "1" } },
    { videoReference: { ...draft.videoReference, tokenPriceCredits: "1" } },
  ]) assert.ok(output.validateDrafts([{ ...draft, ...patch }], [provider]), JSON.stringify(patch));
});

test("ToAPIs preset adds eight distinct unpriced tiers and preserves Ark entries", async () => {
  const f = await mountModels([model], [provider, { ...provider, id: "toapis", name: "ToAPIs", baseUrl: "https://toapis.com/v1" }]);
  let tree = clickPreset(f, "ToAPIs Seedance 2.0");
  const emptyPrices = nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价") && node.props.value === "");
  assert.equal(emptyPrices.length, 8, "presets must not invent prices");
  for (const price of emptyPrices) price.props.onChange({ target: { value: "0.5" } });
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.equal(saved.length, 9);
  assert.equal(saved[0].adapter, "ark");
  const added = saved.filter((item) => item.adapter === "toapis");
  assert.equal(added.length, 8);
  assert.deepEqual([...new Set(added.map((item) => item.upstreamModel))], ["seedance-2-mini", "seedance-2-fast", "seedance-2"]);
  assert.ok(added.every((item) => item.id.startsWith("toapis-") && item.minDuration === 4 && item.maxDuration === 15));
  assert.ok(added.every((item) => item.generateAudio === true));
  assert.equal(nodes(tree, (node) => (node.props?.["aria-label"] ?? "").includes("视频参考 token")).length, 0);
  assert.match(nodeText(tree), /配置已同步/);
});

test("ToAPIs reference controls expose second pricing and adapter changes invalidate saved capabilities", async () => {
  const f = await mountModels([{ ...toapisModel(), aspectRatios: ["auto", "21:9"] }]);
  let tree = f.render();
  assert.match(nodeText(tree), /按输出秒数/);
  assert.equal(nodes(tree, (node) => (node.props?.["aria-label"] ?? "").includes("视频参考 token")).length, 0);
  const adapter = nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("适配器"))[0];
  assert.ok(adapter);
  adapter.props.onChange("ark");
  tree = f.render();
  assert.match(nodeText(tree), /保存后由平台同步支持比例/);
});

test("ToAPIs preset reference pricing edits every tier and saves the shared per-second rates", async () => {
  const toapis = { ...provider, id: "toapis", name: "ToAPIs", baseUrl: "https://toapis.com/v1" };
  const f = await mountModels([], [toapis]);
  let tree = clickPreset(f, "ToAPIs Seedance 2.0");
  const toggles = nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("启用视频参考"));
  assert.equal(toggles.length, 3);
  for (const toggle of toggles) toggle.props.onChange({ target: { checked: true } });
  tree = f.render();

  const prices = nodes(tree, (node) => /视频参考 .* 售价$/.test(node.props?.["aria-label"] ?? ""));
  const costs = nodes(tree, (node) => /视频参考 .* 成本价$/.test(node.props?.["aria-label"] ?? ""));
  assert.equal(prices.length, 8);
  assert.equal(costs.length, 8);
  assert.ok(prices.every((node) => node.props.value === "" && node.props.placeholder === "待配置"));
  assert.match(nodeText(tree), /与上方档位共用成本价和售价/);
  assert.doesNotMatch(nodeText(tree), /按输出秒数（跟随档位，只读）/);

  for (let index = 0; index < prices.length; index++) {
    costs[index].props.onChange({ target: { value: `0.${index + 1}` } });
    prices[index].props.onChange({ target: { value: `1.${index + 1}` } });
  }
  tree = f.render();
  for (let index = 0; index < prices.length; index++) {
    const mainLabel = prices[index].props["aria-label"].replace(" 视频参考", "");
    const mainCostLabel = costs[index].props["aria-label"].replace(" 视频参考", "");
    assert.equal(nodes(tree, (node) => node.props?.["aria-label"] === mainLabel)[0].props.value, `1.${index + 1}`);
    assert.equal(nodes(tree, (node) => node.props?.["aria-label"] === mainCostLabel)[0].props.value, `0.${index + 1}`);
  }

  // 上方档位修改也必须同步回参考区，不能形成第二套价格来源。
  const firstPriceLabel = prices[0].props["aria-label"];
  nodes(tree, (node) => node.props?.["aria-label"] === firstPriceLabel.replace(" 视频参考", ""))[0].props.onChange({ target: { value: "2" } });
  tree = f.render();
  assert.equal(nodes(tree, (node) => node.props?.["aria-label"] === firstPriceLabel)[0].props.value, "2");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.equal(saved.length, 8);
  for (let index = 0; index < saved.length; index++) {
    const tier = saved[index];
    assert.equal(tier.costMicro, (index + 1) * 10_000_000);
    assert.equal(tier.priceMicro, index === 0 ? 200_000_000 : 100_000_000 + (index + 1) * 10_000_000);
    assert.equal(tier.videoReference.costMicro, tier.costMicro);
    assert.equal(tier.videoReference.priceMicro, tier.priceMicro);
    assert.equal(tier.videoReference.tokenCostMicroPerMillion, 0);
    assert.equal(tier.videoReference.tokenPriceMicroPerMillion, 0);
  }
  assert.match(nodeText(tree), /配置已同步/);
});

test("enabling an unpriced ToAPIs reference still requires a sale price before save", async () => {
  const f = await mountModels([{ ...toapisModel(), priceMicro: 0 }]);
  let tree = f.render();
  const group = nodes(tree, (node) => node.props?.role === "group" && (node.props["aria-label"] ?? "").endsWith("视频参考价格"))[0];
  assert.match(nodeText(group), /缺价/);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();
  assert.equal(f.calls.some((call) => call.options), false);
  assert.match(nodeText(tree), /售价/);
});

test("ToAPIs model discovery requests video and caches separately from Ark", async () => {
  const f = await mountModels([toapisModel()]);
  let tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "获取模型列表")[0].props.onClick();
  tree = await f.settle();
  assert.ok(f.calls.some((call) => call.path === "/providers/ark/models?type=video&adapter=toapis"));
  assert.equal(nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("从供应商列表选择")).length, 1);
  const adapter = nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("适配器"))[0];
  adapter.props.onChange("ark");
  tree = f.render();
  assert.equal(nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("从供应商列表选择")).length, 0);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "获取模型列表")[0].props.onClick();
  await f.settle();
  assert.ok(f.calls.some((call) => call.path === "/providers/ark/models?base=prefix"));
});

test("ToAPIs preset does not bind an unrelated Ark supplier", async () => {
  const f = await mountModels([model]);
  const tree = clickPreset(f, "ToAPIs Seedance 2.0");
  assert.equal(nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("适配器")).length, 1);
  assert.match(nodeText(tree), /1 个上游模型/);
});

test("ToAPIs Seedance 2.5 preset keeps resolution-specific token prices through save and JSON round trip", async () => {
  const toapis = { ...provider, id: "toapis", name: "ToAPIs", baseUrl: "https://toapis.com/v1" };
  const f = await mountModels([], [toapis]);
  let tree = clickPreset(f, "ToAPIs Seedance 2.5");
  // Token 档位的成本和售价当前按截图同价配置，毛利应显示 0.0%，不能退化为“—”。
  assert.deepEqual(
    nodes(tree, (node) => node.type === "td" && node.props?.className === "num media-margin").map(nodeText),
    ["0.0%", "0.0%", "0.0%"],
  );
  const jsonButton = nodes(tree, (node) => node.type === "button" && nodeText(node) === "JSON 批量编辑")[0];
  assert.ok(jsonButton);
  jsonButton.props.onClick();
  tree = f.render();
  const json = nodes(tree, (node) => node.type === "textarea" && node.props["aria-label"] === "媒体模型 JSON")[0];
  const initial = JSON.parse(json.props.value);
  assert.equal(initial.length, 3);
  assert.deepEqual(initial.map((item) => [item.upstreamModel, item.resolutions[0], item.billingUnit, item.tokenPriceMicroPerMillion]), [
    ["seedance-2-5", "480p", "token", 7_000_000_000],
    ["seedance-2-5", "720p", "token", 7_000_000_000],
    ["seedance-2-5", "1080p", "token", 7_700_000_000],
  ]);
  assert.deepEqual(initial.map((item) => item.videoReference?.tokenPriceMicroPerMillion), [4_200_000_000, 4_200_000_000, 4_600_000_000]);

  const save = nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0];
  assert.equal(save.props.disabled, false);
  save.props.onClick();
  tree = await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.deepEqual(saved.map((item) => [item.resolutions[0], item.billingUnit, item.priceMicro, item.tokenPriceMicroPerMillion]), [
    ["480p", "token", 0, 7_000_000_000],
    ["720p", "token", 0, 7_000_000_000],
    ["1080p", "token", 0, 7_700_000_000],
  ]);
  assert.deepEqual(saved.map((item) => [item.tokenCostMicroPerMillion, item.tokenPriceMicroPerMillion]), [
    [7_000_000_000, 7_000_000_000], [7_000_000_000, 7_000_000_000], [7_700_000_000, 7_700_000_000],
  ]);
  assert.deepEqual(saved.map((item) => [item.videoReference.tokenCostMicroPerMillion, item.videoReference.tokenPriceMicroPerMillion]), [
    [4_200_000_000, 4_200_000_000], [4_200_000_000, 4_200_000_000], [4_600_000_000, 4_600_000_000],
  ]);
  const roundTripped = saved.map((item) => output.toApiModel(output.draftsFromJson(JSON.stringify([item]))[0]));
  assert.deepEqual(roundTripped.map((item) => [item.id, item.billingUnit, item.tokenPriceMicroPerMillion, item.videoReference?.tokenPriceMicroPerMillion]), saved.map((item) => [item.id, item.billingUnit, item.tokenPriceMicroPerMillion, item.videoReference?.tokenPriceMicroPerMillion]));
  assert.match(nodeText(tree), /配置已同步/);
});

test("ToAPIs Seedance 2.5 Ext preset uses the exact request model ID and fixed price", async () => {
  const toapis = { ...provider, id: "toapis", name: "ToAPIs", baseUrl: "https://toapis.com/v1" };
  const f = await mountModels([], [toapis]);
  let tree = clickPreset(f, "ToAPIs Seedance 2.5 Ext");
  const jsonButton = nodes(tree, (node) => node.type === "button" && nodeText(node) === "JSON 批量编辑")[0];
  jsonButton.props.onClick();
  tree = f.render();
  const json = nodes(tree, (node) => node.type === "textarea" && node.props["aria-label"] === "媒体模型 JSON")[0];
  const initial = JSON.parse(json.props.value);
  assert.deepEqual(initial.map((item) => [item.id, item.upstreamModel, item.billingUnit, item.priceMicro]), [
    ["toapis-seedance-2.5-ext-720p", "seedance-2.5-ext", "request", 875_000_000],
  ]);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.equal(saved[0].upstreamModel, "seedance-2.5-ext");
  assert.equal(saved[0].billingUnit, "request");
  assert.equal(saved[0].costMicro, 875_000_000);
  assert.equal(saved[0].priceMicro, 875_000_000);
  assert.equal(saved[0].videoReference?.priceMicro, 875_000_000);
  assert.equal(output.toApiModel(output.draftsFromJson(JSON.stringify([saved[0]]))[0]).upstreamModel, "seedance-2.5-ext");
});

const minimaxModel = (upstreamModel = "MiniMax-H3") => ({
  ...toapisModel(), id: `toapis-${upstreamModel}-768p`, name: `ToAPIs ${upstreamModel} 768p`,
  upstreamModel, resolutions: ["768p"], minDuration: 4,
  videoReference: undefined, generateAudio: false,
});

test("MiniMax H3 validates exact family capabilities without expanding Seedance", () => {
  for (const [upstream, resolutions, min] of [
    ["MiniMax-H3", ["768p", "2K"], 4], ["MiniMax-H3-Max", ["480p", "768p"], 4],
    ["MiniMax-H3-Max-Turbo", ["480p", "768p"], 4],
  ]) {
    for (const resolution of resolutions) {
      const draft = output.toDraft({ ...minimaxModel(upstream), resolutions: [resolution] });
      assert.equal(output.validateDrafts([draft], [provider]), null, `${upstream}/${resolution}`);
      for (const patch of [{ resolutions: ["720p"] }, { minDuration: String(min - 1) }, { maxDuration: "16" }, { generateAudio: true }]) {
        assert.ok(output.validateDrafts([{ ...draft, ...patch }], [provider]), JSON.stringify(patch));
      }
    }
  }
  const h3 = output.toDraft(minimaxModel());
  const reference = { ...output.toDraft(toapisModel()).videoReference };
  assert.equal(output.validateDrafts([{ ...h3, videoReference: reference }], [provider]), null);
  assert.ok(output.validateDrafts([{ ...h3, upstreamModel: "MiniMax-H3-Max-Turbo", minDuration: "3", videoReference: reference }], [provider]));
  assert.ok(output.validateDrafts([{ ...h3, upstreamModel: "minimax-h3" }], [provider]));
  assert.ok(output.validateDrafts([{ ...h3, upstreamModel: "toString" }], [provider]));
  assert.ok(output.validateDrafts([{ ...h3, resolutions: ["2k"] }], [provider]));
  assert.ok(output.validateDrafts([{ ...output.toDraft(toapisModel()), resolutions: ["768p"] }], [provider]));
});

test("MiniMax H3 preset adds six unpriced tiers, preserves Seedance and round-trips JSON", async () => {
  const f = await mountModels([toapisModel()], [provider, { ...provider, id: "toapis", baseUrl: "https://toapis.cn/v1" }]);
  let tree = clickPreset(f, "ToAPIs MiniMax H3");
  const emptyPrices = nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价") && node.props.value === "");
  assert.equal(emptyPrices.length, 6);
  for (const price of emptyPrices) price.props.onChange({ target: { value: "0.5" } });
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  const added = saved.filter((item) => item.upstreamModel.startsWith("MiniMax-"));
  assert.equal(saved.length, 7);
  assert.equal(added.length, 6);
  assert.deepEqual(added.map((item) => item.resolutions[0]), ["768p", "2K", "480p", "768p", "480p", "768p"]);
  assert.ok(added.every((item) => item.adapter === "toapis" && item.generateAudio === false && item.maxDuration === 15));
  assert.deepEqual(added.map((item) => item.minDuration), [4, 4, 4, 4, 4, 4]);
  const imported = output.draftsFromJson(JSON.stringify(added));
  assert.ok(imported.every((draft) => output.toApiModel(draft).adapter === "toapis"));
});

test("MiniMax controls explain audio and adaptive frames, block Turbo references and keep invalid import evidence", async () => {
  const f = await mountModels([minimaxModel("MiniMax-H3-Max-Turbo")]);
  let tree = f.render();
  assert.match(nodeText(tree), /由模型决定/);
  assert.match(nodeText(tree), /首尾帧.*自适应/);
  assert.equal(nodes(tree, (node) => node.type === "button" && nodeText(node) === "生成音频").length, 0);
  assert.equal(nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("启用视频参考")).length, 0);
  const adapter = nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("适配器"))[0];
  assert.equal(adapter.props.options.find((option) => option.value === "toapis").label, "ToAPIs");
  const invalid = { ...minimaxModel("MiniMax-H3-Max-Turbo"), generateAudio: true, videoReference: toapisModel().videoReference };
  const imported = output.draftsFromJson(JSON.stringify([invalid]))[0];
  assert.equal(output.toApiModel(imported).generateAudio, true);
  assert.ok(output.toApiModel(imported).videoReference);
  assert.ok(output.validateDrafts([imported], [provider]));
  tree = f.render();
  nodes(tree, (node) => node.props?.["aria-label"] === "模型 ToAPIs MiniMax-H3-Max-Turbo 上游模型")[0].props.onChange({ target: { value: "MiniMax-H3" } });
  tree = f.render();
  assert.match(nodeText(tree), /保存后由平台同步支持比例/);
  assert.equal(nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("启用视频参考")).length, 1);
});

const gptImageModel = (upstreamModel = "gpt-image-2", resolution = "1K") => ({
  ...model, id: `toapis-${upstreamModel}-${resolution}`, name: `ToAPIs ${upstreamModel} ${resolution}`,
  kind: "image", adapter: "toapis", upstreamModel, resolutions: [resolution], durations: undefined,
  generateAudio: false,
});

test("GPT image SKUs preserve one canonical resolution through load, save and JSON", () => {
  for (const upstream of ["gpt-image-2", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst"]) {
    for (const resolution of ["1K", "2K", "4K"]) {
      const draft = output.toDraft(gptImageModel(upstream, resolution));
      assert.equal(output.validateDrafts([draft], [provider]), null);
      const saved = output.toApiModel(draft);
      assert.deepEqual(Array.from(saved.resolutions), [resolution]);
      assert.equal(saved.minDuration, undefined);
      assert.equal(saved.generateAudio, false);
      const imported = output.draftsFromJson(JSON.stringify([saved]))[0];
      assert.deepEqual(Array.from(output.toApiModel(imported).resolutions), [resolution]);
      assert.equal(output.familyNameOf(draft), `ToAPIs ${upstream}`);
      for (const patch of [{ resolutions: [] }, { resolutions: ["1K", "2K"] }, { resolutions: ["3K"] }, { resolutions: ["1k"] }, { generateAudio: true }, { kind: "video" }]) {
        assert.ok(output.validateDrafts([{ ...draft, ...patch }], [provider]), `${upstream}: ${JSON.stringify(patch)}`);
      }
    }
  }
  const unsupported = output.toDraft(gptImageModel("gpt-image-2.5"));
  assert.ok(output.validateDrafts([unsupported], [provider]));
  const legacy = output.toDraft({ ...gptImageModel(), adapter: "ark", resolutions: [] });
  assert.deepEqual(Array.from(output.toApiModel(legacy).resolutions), []);
});

test("GPT image preset adds nine unpriced independent image tiers without replacing old models", async () => {
  const f = await mountModels([model, toapisModel()], [provider, { ...provider, id: "toapis", baseUrl: "https://api.toapis.com/v1" }]);
  let tree = clickPreset(f, "ToAPIs GPT Image");
  const prices = nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价") && node.props.value === "");
  assert.equal(prices.length, 9, "presets require explicit administrator prices");
  prices.forEach((price, index) => price.props.onChange({ target: { value: String((index + 1) / 10) } }));
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.equal(saved.length, 11);
  assert.equal(saved[0].id, model.id);
  assert.equal(saved[1].id, toapisModel().id);
  const images = saved.filter((item) => item.kind === "image");
  assert.equal(images.length, 9);
  assert.deepEqual([...new Set(images.map((item) => item.upstreamModel))], ["gpt-image-2", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst"]);
  assert.deepEqual(images.map((item) => item.resolutions), Array.from({ length: 3 }, () => [["1K"], ["2K"], ["4K"]]).flat());
  assert.ok(images.every((item) => item.adapter === "toapis" && item.costMicro === 0 && item.priceMicro > 0 && item.minDuration === undefined));
  assert.equal(nodes(tree, (node) => node.props?.["aria-label"] === "模型 ToAPIs GPT Image 2 1K 售价").length, 1);
  assert.match(nodeText(tree), /credit\/张/);

  const reloaded = await mountModels(images);
  let loaded = reloaded.render();
  assert.equal(nodes(loaded, (node) => node.type === "article").length, 3);
  // 多卡目录默认折叠；展开全部后每张卡都应保留原位，不清空档位状态。
  nodes(loaded, (node) => node.type === "button" && nodeText(node) === "全部展开")[0].props.onClick();
  loaded = reloaded.render();
  assert.equal(nodes(loaded, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("档分辨率")).length, 9);
  nodes(loaded, (node) => node.type === "button" && nodeText(node) === "JSON 批量编辑")[0].props.onClick();
  loaded = reloaded.render();
  const json = nodes(loaded, (node) => node.type === "textarea")[0].props.value;
  assert.deepEqual(JSON.parse(json).map((item) => item.resolutions), images.map((item) => item.resolutions));
});

const bananaModel = "gemini-nano-banana-3";
const bananaProvider = { id: "toapis", name: "ToAPIs", baseUrl: "https://api.toapis.cn/v1", enabled: true };

test("Nano Banana 3 preset keeps four tasks and thirteen independently priced tiers through save and reload", async () => {
  const f = await mountModels([model, gptImageModel()], [provider, bananaProvider]);
  let tree = clickPreset(f, "ToAPIs Nano Banana 3");
  tree = clickPreset(f, "ToAPIs Nano Banana 3", tree);
  const prices = nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价") && node.props.value === "");
  assert.equal(prices.length, 13);
  prices.forEach((price, index) => price.props.onChange({ target: { value: String((index + 1) / 10) } }));
  tree = f.render();
  assert.match(nodeText(tree), /合计按 2 张结算/);
  assert.match(nodeText(tree), /按 4 张估价/);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.equal(saved.length, 15);
  assert.deepEqual(saved.slice(0, 2).map(({ id }) => id), [model.id, gptImageModel().id]);
  const images = saved.slice(2);
  assert.equal(new Set(images.map(({ id }) => id)).size, 13);
  assert.equal(new Set(images.map(({ priceMicro }) => priceMicro)).size, 13);
  assert.ok(images.every((item) => item.upstreamModel === bananaModel && item.kind === "image" && item.adapter === "toapis" &&
    item.providerId === bananaProvider.id && !item.generateAudio && item.resolutions.length === 1 && !item.billingUnit));
  const expected = {
    generate: ["1K", "2K", "4K", "8K"], layer: ["1K", "2K", "4K", "8K"],
    svg_layering: ["1K", "2K"], upscale: ["2K", "4K", "8K"],
  };
  for (const [task, resolutions] of Object.entries(expected)) {
    const subset = images.filter((item) => (item.imageTask ?? "generate") === task);
    assert.deepEqual(subset.flatMap((item) => item.resolutions), resolutions);
  }
  assert.ok(images.slice(0, 4).every((item) => !("imageTask" in item)));
  const imported = output.assignFamilyIds(output.draftsFromJson(JSON.stringify(images)));
  assert.equal(output.groupFamilies(imported).length, 4);
  assert.deepEqual(JSON.parse(JSON.stringify(imported.map(output.toApiModel))), images);
  const reloaded = await mountModels(images, [bananaProvider]);
  let loaded = reloaded.render();
  assert.equal(nodes(loaded, (node) => node.type === "article").length, 4);
  nodes(loaded, (node) => node.type === "button" && nodeText(node) === "全部展开")[0].props.onClick();
  loaded = reloaded.render();
  const modes = nodes(loaded, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("图片任务"));
  assert.deepEqual(modes.map((node) => node.props.value), Object.keys(expected));
  const tiers = nodes(loaded, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("档分辨率"));
  assert.equal(tiers.length, 13);
  for (const [index, tier] of tiers.entries()) {
    assert.deepEqual(Array.from(tier.props.options, ({ value }) => value), expected[images[index].imageTask ?? "generate"]);
  }
});

test("Nano Banana 3 validates mode-specific resolutions, supplier and duplicate tiers before saving", () => {
  const draft = output.toDraft(gptImageModel(bananaModel));
  for (const patch of [
    { imageTask: "svg_layering", resolutions: ["4K"] }, { imageTask: "upscale", resolutions: ["1K"] },
    { imageTask: "invalid" }, { imageTask: "layer", upstreamModel: "gpt-image-2" },
    { adapter: "ark" }, { kind: "video" }, { resolutions: ["3K"] }, { resolutions: ["1K", "2K"] },
    { generateAudio: true }, { upstreamModel: bananaModel + "-official" },
  ]) {
    assert.ok(output.validateDrafts([{ ...draft, ...patch }], [provider]), JSON.stringify(patch));
  }
  const duplicate = { ...draft, id: "another-alias" };
  assert.match(output.validateDrafts([draft, duplicate], [provider]), /档位重复/);
  assert.throws(() => output.draftsFromJson(JSON.stringify([{ ...gptImageModel(bananaModel), imageTask: "unknown" }])), /imageTask/);
});

test("Nano Banana 3 fills missing resolutions only in the bound channel and preserves renamed SKUs", async () => {
  const second = { ...bananaProvider, id: "second", name: "第二渠道" };
  const fresh = await mountModels([], [bananaProvider, second]);
  let tree = clickPreset(fresh, "ToAPIs Nano Banana 3 · 第二渠道");
  const channels = nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("上游供应商"));
  assert.equal(channels.length, 4);
  assert.ok(channels.every((item) => item.props.value === second.id));
  const custom = { ...gptImageModel(bananaModel), id: "custom-layer-1k", name: "自定义分层 1K", providerId: second.id, imageTask: "layer" };
  const partial = await mountModels([custom], [bananaProvider, second]);
  tree = clickPreset(partial, "ToAPIs Nano Banana 3");
  assert.equal(nodes(tree, (node) => node.type === "article").length, 4);
  assert.equal(nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价") && node.props.value === "").length, 12);
  assert.equal(nodes(tree, (node) => node.props?.["aria-label"] === "模型 自定义分层 1K 平台模型 ID")[0].props.value, custom.id);
  const blocked = await mountModels([], [provider, { ...bananaProvider, enabled: false }]);
  assert.equal(nodes(clickPreset(blocked, "ToAPIs Nano Banana 3"), (node) => node.type === "article").length, 0);
});

test("GPT image card supports resolution preview and adding tiers with stable SKU ids", async () => {
  const f = await mountModels([gptImageModel()]);
  let tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "+ 2K")[0].props.onClick();
  tree = f.render();
  const addedPrice = nodes(tree, (node) => node.props?.["aria-label"] === "模型 ToAPIs gpt-image-2 2K 售价")[0];
  addedPrice.props.onChange({ target: { value: "0.8" } });
  tree = f.render();
  nodes(tree, (node) => node.props?.["aria-label"] === "预览 2K 档")[0].props.onChange();
  tree = f.render();
  assert.match(nodeText(tree), /2K.*0.8 credit\/张/);
  assert.equal(nodes(tree, (node) => node.props?.["aria-label"] === "模型 ToAPIs gpt-image-2 2K 平台模型 ID")[0].props.value, "toapis-gpt-image-2-2K");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "移除")[1].props.onClick();
  tree = f.render();
  assert.equal(nodes(tree, (node) => node.type === "button" && nodeText(node) === "移除")[0].props.disabled, true);
});

test("ToAPIs image discovery uses image type and isolates cache from video on the same provider", async () => {
  const f = await mountModels([gptImageModel()]);
  let tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "获取模型列表")[0].props.onClick();
  tree = await f.settle();
  assert.ok(f.calls.some((call) => call.path === "/providers/ark/models?type=image&adapter=toapis"));
  assert.equal(nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("从供应商列表选择")).length, 1);
  nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("类型"))[0].props.onChange("video");
  tree = f.render();
  assert.equal(nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("从供应商列表选择")).length, 0);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "获取模型列表")[0].props.onClick();
  await f.settle();
  assert.ok(f.calls.some((call) => call.path === "/providers/ark/models?type=video&adapter=toapis"));
});

test("multi-card catalogs collapse to one-line summaries and keep editing one card at a time", async () => {
  const priced = { ...model, durations: undefined, minDuration: 4, maxDuration: 15 };
  const unpriced = {
    ...model, id: "seedream-pro", name: "Seedream Pro", kind: "image",
    upstreamModel: "doubao-seedream-pro", resolutions: [], durations: undefined,
    minDuration: undefined, maxDuration: undefined, priceMicro: 0,
  };
  const f = await mountModels([priced, unpriced]);
  let tree = f.render();
  assert.equal(nodes(tree, (node) => node.type === "article").length, 2);
  // 摘要行展开器以 aria-controls 指向卡片编辑体区分于预设、分区等 aria-expanded 控件。
  const toggles = nodes(tree, (node) =>
    node.type === "button" && String(node.props?.["aria-controls"] ?? "").startsWith("media-family-body-"))
  assert.equal(toggles.length, 2);
  assert.ok(toggles.every((toggle) => toggle.props["aria-expanded"] === false), "many cards start collapsed");
  const bodyHidden = () => nodes(tree, (node) => typeof node.props?.id === "string" && node.props.id.startsWith("media-family-body-"));
  assert.ok(bodyHidden().every((body) => body.props.hidden === true));
  assert.match(nodeText(tree), /缺 1 档价格/);
  assert.match(nodeText(tree), /已配置/);

  toggles[0].props.onClick();
  tree = f.render();
  assert.equal(bodyHidden()[0].props.hidden, false, "the edited card expands in place");
  assert.equal(bodyHidden()[1].props.hidden, true);

  const search = nodes(tree, (node) => node.props?.["aria-label"] === "搜索媒体模型")[0];
  search.props.onChange({ target: { value: "seedream" } });
  tree = f.render();
  assert.equal(nodes(tree, (node) => node.type === "article").length, 1);
  assert.match(nodeText(tree), /Seedream Pro/);

  search.props.onChange({ target: { value: "" } });
  tree = f.render();
  const attention = nodes(tree, (node) => node.type === "button" && nodeText(node) === "待处理 1")[0];
  assert.ok(attention, "attention filter surfaces the unpriced card");
  attention.props.onClick();
  tree = f.render();
  assert.equal(nodes(tree, (node) => node.type === "article").length, 1);
  assert.match(nodeText(tree), /缺 1 档价格/);
});

test("a validation failure expands and reveals the offending collapsed card", async () => {
  const priced = { ...model, durations: undefined, minDuration: 4, maxDuration: 15 };
  const unpriced = {
    ...model, id: "seedream-pro", name: "Seedream Pro", kind: "image",
    upstreamModel: "doubao-seedream-pro", resolutions: [], durations: undefined,
    minDuration: undefined, maxDuration: undefined, priceMicro: 0,
  };
  const f = await mountModels([priced, unpriced]);
  let tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = f.render();
  assert.equal(f.calls.filter((call) => call.options).length, 0, "invalid catalogs never reach the API");
  assert.match(nodeText(tree), /「Seedream Pro」单价需在 0–100 credit 之间/);
  const bodies = nodes(tree, (node) => typeof node.props?.id === "string" && node.props.id.startsWith("media-family-body-"));
  assert.equal(bodies[1].props.hidden, false, "the offending card is revealed");
  assert.equal(bodies[0].props.hidden, true);
});

test("page sections switch without dropping the model draft in progress", async () => {
  const f = await mountModels([{ ...model, durations: undefined, minDuration: 4, maxDuration: 15 }]);
  let tree = f.render();
  nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价"))[0].props.onChange({ target: { value: "0.7" } });
  tree = f.render();
  const panels = () => nodes(tree, (node) => typeof node.props?.id === "string" && node.props.id.startsWith("media-panel-"));
  assert.deepEqual(panels().map((panel) => panel.props.hidden), [false, true, true, true]);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "原片解析与定价")[0].props.onClick();
  tree = f.render();
  assert.deepEqual(panels().map((panel) => panel.props.hidden), [true, false, true, true]);
  assert.ok(nodes(tree, (node) => node.type === "SourceParserStatus").length === 1);
  nodes(tree, (node) => node.props?.id === "media-tab-reconcile")[0].props.onClick();
  tree = f.render();
  assert.deepEqual(panels().map((panel) => panel.props.hidden), [true, true, false, true]);
  assert.equal(nodes(tree, (node) => node.type === "MediaReconciliation").length, 1);
  const audioTab = nodes(tree, (node) => node.props?.id === "media-tab-audio")[0];
  assert.equal(nodeText(audioTab), "Seed Audio");
  audioTab.props.onClick();
  tree = f.render();
  assert.deepEqual(panels().map((panel) => panel.props.hidden), [true, true, true, false]);
  assert.equal(nodes(tree, (node) => node.type === "BatchAudio").length, 1);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "模型清单")[0].props.onClick();
  tree = f.render();
  assert.match(nodeText(tree), /有未保存修改/);
  assert.equal(nodes(tree, (node) => (node.props?.["aria-label"] ?? "").endsWith("售价"))[0].props.value, "0.7");
});

test("media route pools round trip per SKU through price edits and JSON without changing capability identity", () => {
  const routes = [{ providerId: provider.id, priority: 0, weight: 2, enabled: true }, { providerId: "other", priority: 100, weight: 1, enabled: false }];
  const draft = output.toDraft({ ...model, routes });
  const saved = output.toApiModel({ ...draft, priceCredits: "0.5" });
  assert.deepEqual(JSON.parse(JSON.stringify(saved.routes)), routes);
  assert.deepEqual(JSON.parse(JSON.stringify(output.toApiModel(output.draftsFromJson(JSON.stringify([saved]))[0]).routes)), routes);
  assert.equal(saved.adapter, model.adapter);
  assert.equal(saved.upstreamModel, model.upstreamModel);
  assert.equal(output.toApiModel(output.toDraft(model)).routes, undefined);
  assert.equal(output.toApiModel({ ...draft, routes: [] }).routes, undefined);
});

test("media pools reject duplicate or missing suppliers and invalid priority or weight while allowing explicit all-disabled pools", () => {
  const route = { providerId: provider.id, priority: "100", weight: "1", enabled: true };
  assert.equal(output.mediaRouteProblem([{ ...route, enabled: false }], [provider]), null);
  for (const routes of [
    [{ ...route, providerId: "missing" }], [route, { ...route }],
    [{ ...route, priority: "1.2" }], [{ ...route, priority: "1e2" }], [{ ...route, priority: "1000001" }],
    [{ ...route, weight: "0" }], [{ ...route, weight: "2x" }], [{ ...route, weight: "10001" }],
    Array.from({ length: 33 }, () => route),
  ]) assert.ok(output.mediaRouteProblem(routes, [provider]), JSON.stringify(routes));
  assert.throws(() => output.draftsFromJson(JSON.stringify([{ ...model, routes: { providerId: provider.id } }])), /路由池必须是数组/);
  assert.throws(() => output.draftsFromJson(JSON.stringify([{ ...model, routes: [{ ...route, priority: 100, weight: 1, adapter: "toapis" }] }])), /适配器由档位共享/);
});

test("editing a media SKU route marks the catalog dirty and preserves other tiers' independent pools", async () => {
  const models = [
    { ...model, routes: [{ providerId: provider.id, priority: 100, weight: 1, enabled: true }] },
    { ...model, id: "video-model-1080p", name: "Video model 1080p", resolutions: ["1080p"], routes: [{ providerId: provider.id, priority: 200, weight: 4, enabled: false }] },
  ];
  const f = await mountModels(models);
  let tree = f.render();
  const weight = nodes(tree, (node) => String(node.props?.["aria-label"] ?? "").includes("720p 路由 1 权重"))[0];
  assert.ok(weight);
  weight.props.onChange({ target: { value: "3" } });
  tree = f.render();
  assert.match(nodeText(tree), /有未保存修改/);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.deepEqual(saved[0].routes, [{ providerId: provider.id, priority: 100, weight: 3, enabled: true }]);
  assert.deepEqual(saved[1].routes, models[1].routes);
});

test("Seedance 2.5 allows 30 seconds and the Ext preset carries request duration tiers", async () => {
  const toapisProvider = { id: "toapis", name: "ToAPIs", baseUrl: "https://toapis.com/v1", enabled: true };
  const standard = output.toDraft({
    ...model,
    id: "toapis-seedance-2-5-720p",
    name: "ToAPIs Seedance 2.5 720p",
    providerId: toapisProvider.id,
    adapter: "toapis",
    upstreamModel: "seedance-2-5",
    minDuration: 4,
    maxDuration: 30,
    durations: undefined,
    billingUnit: "token",
    priceMicro: 0,
    tokenPriceMicroPerMillion: 7_000_000_000,
    generateAudio: true,
  });
  assert.equal(standard.maxDuration, "30");
  assert.equal(output.validateDrafts([standard], [provider, toapisProvider]), null);

  const f = await mountModels([], [provider, toapisProvider]);
  let tree = clickPreset(f, "ToAPIs Seedance 2.5 Ext");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "JSON 批量编辑")[0].props.onClick();
  tree = f.render();
  const text = nodes(tree, (node) => node.type === "textarea" && node.props["aria-label"] === "媒体模型 JSON")[0].props.value;
  const ext = JSON.parse(text).find((tier) => tier.id === "toapis-seedance-2.5-ext-720p");
  assert.equal(ext.minDuration, 4);
  assert.equal(ext.maxDuration, 30);
  assert.equal(ext.billingUnit, "request");
  assert.deepEqual(ext.requestPriceTiers, [
    { minDuration: 4, maxDuration: 14, costMicro: 875_000_000, priceMicro: 875_000_000 },
    { minDuration: 15, maxDuration: 30, costMicro: 1_750_000_000, priceMicro: 1_750_000_000 },
  ]);
});

test("Ext preset upgrades an existing fixed-price request SKU to duration tiers", async () => {
  const toapisProvider = { id: "toapis", name: "ToAPIs", baseUrl: "https://toapis.com/v1", enabled: true };
  const f = await mountModels([{
    ...model,
    id: "toapis-seedance-2.5-ext-720p",
    name: "ToAPIs Seedance 2.5 Ext 720p",
    providerId: toapisProvider.id,
    adapter: "toapis",
    upstreamModel: "seedance-2.5-ext",
    resolutions: ["720p"],
    minDuration: 4,
    maxDuration: 15,
    durations: undefined,
    billingUnit: "request",
    priceMicro: 875_000_000,
    costMicro: 875_000_000,
    priceVersion: "v1",
    generateAudio: true,
    videoReference: {
      maxDurationSeconds: 15,
      maxImages: 8,
      costMicro: 875_000_000,
      priceMicro: 875_000_000,
      tokenCostMicroPerMillion: 0,
      tokenPriceMicroPerMillion: 0,
    },
  }], [provider, toapisProvider]);
  let tree = clickPreset(f, "ToAPIs Seedance 2.5 Ext");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "JSON 批量编辑")[0].props.onClick();
  tree = f.render();
  const text = nodes(tree, (node) => node.type === "textarea" && node.props["aria-label"] === "媒体模型 JSON")[0].props.value;
  const ext = JSON.parse(text).find((tier) => tier.id === "toapis-seedance-2.5-ext-720p");
  assert.equal(ext.minDuration, 4);
  assert.equal(ext.maxDuration, 30);
  assert.deepEqual(ext.requestPriceTiers, [
    { minDuration: 4, maxDuration: 14, costMicro: 875_000_000, priceMicro: 875_000_000 },
    { minDuration: 15, maxDuration: 30, costMicro: 1_750_000_000, priceMicro: 1_750_000_000 },
  ]);
});

const arkSeedance25Model = () => ({
  ...model,
  id: "seedance-2.5-720p",
  name: "Seedance 2.5 720p",
  upstreamModel: "doubao-seedance-2-5-260628",
  durations: undefined,
  minDuration: 4,
  maxDuration: 30,
});

test("Ark Seedance 2.5 preset uses the official model and three explicitly priced token resolution tiers", async () => {
  const f = await mountModels([]);
  let tree = clickPreset(f, "火山 Seedance 2.5");
  const units = nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("计费单位"));
  assert.equal(units.length, 3);
  assert.ok(units.every((unit) => unit.props.value === "token"));
  const prices = nodes(tree, (node) => node.type === "input" && (node.props?.["aria-label"] ?? "").endsWith("Token 售价 credit/1M token"));
  const costs = nodes(tree, (node) => node.type === "input" && (node.props?.["aria-label"] ?? "").endsWith("Token 成本 credit/1M token"));
  assert.equal(prices.length, 3);
  assert.equal(costs.length, 3);
  assert.ok(prices.every((input) => input.props.value === ""), "administrator must set prices");
  assert.ok(costs.every((input) => input.props.value === ""), "administrator must set costs");
  for (const input of prices) input.props.onChange({ target: { value: "0.5" } });
  for (const input of costs) input.props.onChange({ target: { value: "0" } });
  tree = f.render();
  const resolution = nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").includes("第 1 档分辨率"))[0];
  assert.deepEqual(Array.from(resolution.props.options, (option) => option.value), ["480p", "720p", "1080p"]);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.deepEqual(saved.map((tier) => [tier.upstreamModel, tier.resolutions[0], tier.minDuration, tier.maxDuration]), [
    ["doubao-seedance-2-5-260628", "480p", 4, 30],
    ["doubao-seedance-2-5-260628", "720p", 4, 30],
    ["doubao-seedance-2-5-260628", "1080p", 4, 30],
  ]);
  assert.ok(saved.every((tier) => tier.billingUnit === "token" && tier.tokenPriceMicroPerMillion === 50_000_000));
  assert.ok(saved.every((tier) => tier.videoReference === undefined));
});

test("enabling Ark Seedance 2.5 reference defaults to 30 seconds and saves the entered token price", async () => {
  const f = await mountModels([arkSeedance25Model()]);
  let tree = f.render();
  nodes(tree, (node) => node.props?.["aria-label"] === "模型 Seedance 2.5 启用视频参考")[0].props.onChange({ target: { checked: true } });
  tree = f.render();
  const referenceDuration = nodes(tree, (node) => node.props?.["aria-label"] === "模型 Seedance 2.5 视频参考时长上限")[0];
  assert.equal(referenceDuration.props.value, "30");
  assert.equal(referenceDuration.props.max, 30);
  nodes(tree, (node) => node.props?.["aria-label"] === "模型 Seedance 2.5 视频参考 token 售价")[0].props.onChange({ target: { value: "2" } });
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body)[0];
  assert.equal(saved.videoReference.maxDurationSeconds, 30);
  assert.equal(saved.videoReference.tokenPriceMicroPerMillion, 200_000_000);
});

test("Ark Seedance 2.5 preset explicitly repairs the previous invalid model without replacing existing prices", async () => {
  const f = await mountModels([{
    ...arkSeedance25Model(),
    upstreamModel: "doubao-seedance-2-5-pro-260128",
    priceVersion: "existing-version",
  }]);
  let tree = clickPreset(f, "火山 Seedance 2.5");
  for (const input of nodes(tree, (node) => node.type === "input" && (node.props?.["aria-label"] ?? "").endsWith("售价") && node.props.value === "")) {
    input.props.onChange({ target: { value: "0.5" } });
  }
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.equal(saved.length, 3);
  assert.ok(saved.every((tier) => tier.upstreamModel === "doubao-seedance-2-5-260628"));
  assert.ok(saved.every((tier) => tier.priceVersion === "existing-version"));
  assert.equal(saved.find((tier) => tier.id === "seedance-2.5-720p").priceMicro, model.priceMicro);
  assert.ok(saved.every((tier) => tier.billingUnit === undefined), "existing second billing remains unchanged on repaired and added tiers");
});

test("Ark Seedance 2.5 preset preserves an existing second-billed family when adding missing tiers", async () => {
  const f = await mountModels([arkSeedance25Model()]);
  let tree = clickPreset(f, "火山 Seedance 2.5");
  for (const input of nodes(tree, (node) => node.type === "input" && (node.props?.["aria-label"] ?? "").endsWith("售价") && node.props.value === "")) {
    input.props.onChange({ target: { value: "0.5" } });
  }
  tree = f.render();
  const units = nodes(tree, (node) => node.type === "Select" && (node.props.ariaLabel ?? "").endsWith("计费单位"));
  assert.equal(units.length, 3);
  assert.ok(units.every((unit) => unit.props.value === "second"));
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.ok(saved.every((tier) => tier.billingUnit === undefined));
  assert.equal(saved.find((tier) => tier.id === "seedance-2.5-720p").priceMicro, model.priceMicro);
});

test("Ark Seedance 2.5 rejects unsupported resolution and reference lengths while retaining 30-second audio through JSON", () => {
  const draft = output.toDraft({
    ...arkSeedance25Model(),
    videoReference: { ...capability, maxDurationSeconds: 30, maxAudioSeconds: 30 },
  });
  assert.equal(output.validateDrafts([draft], [provider]), null);
  for (const duration of ["1", "31"]) {
    assert.match(output.validateDrafts([{ ...draft, videoReference: { ...draft.videoReference, maxDurationSeconds: duration } }], [provider]), /视频参考片段上限必须为 2–30 秒/);
  }
  assert.match(output.validateDrafts([{ ...draft, resolutions: ["4k"] }], [provider]), /仅支持 480p、720p、1080p/);
  const imported = output.draftsFromJson(JSON.stringify([output.toApiModel(draft)]))[0];
  assert.equal(imported.videoReference.maxAudioSeconds, "30");
  assert.equal(output.toApiModel(imported).videoReference.maxAudioSeconds, 30);
  assert.equal(output.validateDrafts([imported], [provider]), null);
  assert.match(output.validateDrafts([{ ...imported, videoReference: { ...imported.videoReference, maxAudioSeconds: "31" } }], [provider]), /参考音频上限/);
});

test("Wan 3.0 presets save both models with exact resolution prices and reference capabilities", async () => {
  const toapisProvider = { id: "toapis", name: "ToAPIs", baseUrl: "https://toapis.cn/v1", enabled: true };
  const f = await mountModels([], [provider, toapisProvider]);
  let tree = clickPreset(f, "ToAPIs Wan 3.0 / Prime");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.deepEqual(saved.map((m) => [m.upstreamModel, m.resolutions[0], m.costMicro, m.priceMicro]), [
    ["wan3.0-video", "480p", 23030000, 35000000],
    ["wan3.0-video", "720p", 46060000, 70000000],
    ["wan3.0-video", "1080p", 92050000, 140000000],
    ["wan3.0-video-prime", "480p", 35980000, 47600000],
    ["wan3.0-video-prime", "720p", 72030000, 98000000],
    ["wan3.0-video-prime", "1080p", 144000000, 196000000],
  ]);
  assert.ok(saved.every((m) => m.minDuration === 2 && m.maxDuration === 30 && m.generateAudio));
  assert.ok(saved.every((m) => m.videoReference.maxDurationSeconds === 15 && m.videoReference.maxImages === 10));
  assert.ok(saved.every((m) => m.videoReference.priceMicro === m.priceMicro && m.videoReference.costMicro === m.costMicro));
  assert.ok(saved.every((m) => output.validateDrafts([output.toDraft(m)], [toapisProvider]) === null));
  const draft = output.toDraft(saved[0]);
  assert.match(output.validateDrafts([{ ...draft, resolutions: ["4k"] }], [toapisProvider]), /分辨率/);
  assert.match(output.validateDrafts([{ ...draft, minDuration: "1" }], [toapisProvider]), /2–30/);
  assert.match(output.validateDrafts([{ ...draft, billingUnit: "token" }], [toapisProvider]), /按秒/);
});

test("MAGI-2 preset saves per-second pricing for multimodal references", async () => {
  const toapisProvider = { id: "toapis", name: "ToAPIs", baseUrl: "https://toapis.cn/v1", enabled: true };
  const f = await mountModels([], [provider, toapisProvider]);
  let tree = clickPreset(f, "ToAPIs MAGI-2");
  assert.match(nodeText(tree), /10 图 \/ 5 视频 \/ 5 音频/);
  for (const [field, initialValue, value] of [["成本价", "0", "0.2"], ["售价", "", "0.5"]]) {
    const [input] = nodes(tree, (node) => node.type === "input" && (node.props?.["aria-label"] ?? "").endsWith(field));
    assert.equal(input.props.value, initialValue);
    input.props.onChange({ target: { value } });
  }
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.deepEqual(saved.map((m) => [m.upstreamModel, m.resolutions[0], m.costMicro, m.priceMicro]), [
    ["magi-2", "1080p", 20_000_000, 50_000_000],
  ]);
  assert.equal(saved[0].minDuration, 4);
  assert.equal(saved[0].maxDuration, 30);
  assert.equal(saved[0].generateAudio, true);
  assert.equal(saved[0].videoReference.maxDurationSeconds, 30);
  assert.equal(saved[0].videoReference.maxImages, 10);
  assert.equal(saved[0].videoReference.maxAudioSeconds, 30);
  assert.equal(saved[0].videoReference.costMicro, 20_000_000);
  assert.equal(saved[0].videoReference.priceMicro, 50_000_000);
  assert.equal(output.validateDrafts([output.toDraft(saved[0])], [toapisProvider]), null);
});

test("Seedance Flash preset saves its token rates and distinct reference capacity", async () => {
  const f=await mountModels([]);
  let tree=clickPreset(f,"火山 Seedance 2.5 Flash");
  assert.match(nodeText(tree),/10 图 \/ 5 视频 \/ 5 音频/);
  nodes(tree,(node)=>node.type==="button"&&nodeText(node)==="保存配置")[0].props.onClick();
  await f.settle();
  const saved=JSON.parse(f.calls.find((call)=>call.options).options.body);
  assert.deepEqual(saved.map((m)=>[m.upstreamModel,m.resolutions[0],m.minDuration,m.maxDuration]),[
    ["doubao-seedance-2-5-flash-261115","480p",4,30], ["doubao-seedance-2-5-flash-261115","720p",4,30],
  ]);
  assert.ok(saved.every((m)=>m.tokenCostMicroPerMillion===4_600_000_000 && m.tokenPriceMicroPerMillion===6_571_428_600 && m.videoReference.tokenCostMicroPerMillion===2_800_000_000 && m.videoReference.tokenPriceMicroPerMillion===4_000_000_000 && m.videoReference.maxDurationSeconds===30));
  const draft=output.toDraft(saved[0]);
  assert.match(output.validateDrafts([{...draft,resolutions:["1080p"]}],[provider]),/Flash 仅支持 480p、720p/);
});

test("TokenEasy Flash preset keeps its relay protocol, reference limits and token prices", async () => {
  const tokeneasyProvider = { id: "tokeneasy", name: "TokenEasy", baseUrl: "https://api.tokeneasy.com.cn/v1", enabled: true };
  const f = await mountModels([], [provider, tokeneasyProvider]);
  const tree = clickPreset(f, "TokenEasy Seedance 2.5 Flash");
  assert.match(nodeText(tree), /10 图 \/ 5 视频 · 合计 15/);
  assert.equal(nodes(tree, (node) => node.props?.["aria-label"] === "模型 TokenEasy Seedance 2.5 Flash 参考音频时长上限").length, 0);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  assert.deepEqual(saved.map((m) => [m.id, m.resolutions[0]]), [
    ["tokeneasy-seedance-2.5-flash-480p", "480p"],
    ["tokeneasy-seedance-2.5-flash-720p", "720p"],
  ]);
  for (const model of saved) {
    assert.equal(model.providerId, tokeneasyProvider.id);
    assert.equal(model.adapter, "tokeneasy");
    assert.equal(model.upstreamModel, "doubao-seedance-2-5-flash");
    assert.equal(model.minDuration, 4);
    assert.equal(model.maxDuration, 30);
    assert.equal(model.billingUnit, "token");
    assert.equal(model.generateAudio, true);
    assert.equal(model.tokenCostMicroPerMillion, 3_450_000_000);
    assert.equal(model.tokenPriceMicroPerMillion, 3_450_000_000);
    assert.equal(model.videoReference.tokenCostMicroPerMillion, 2_100_000_000);
    assert.equal(model.videoReference.tokenPriceMicroPerMillion, 2_100_000_000);
    assert.equal(model.videoReference.maxDurationSeconds, 30);
    assert.equal(model.videoReference.maxImages, 8);
    assert.equal(model.videoReference.maxAudioSeconds, undefined);
  }
  const draft = output.draftsFromJson(JSON.stringify(saved))[0];
  assert.equal(output.validateDrafts([draft], [tokeneasyProvider]), null);
  assert.match(output.validateDrafts([{ ...draft, resolutions: ["1080p"] }], [tokeneasyProvider]), /仅支持 480p、720p/);
  assert.match(output.validateDrafts([{ ...draft, minDuration: "3" }], [tokeneasyProvider]), /4–30/);
  assert.match(output.validateDrafts([{ ...draft, upstreamModel: "unknown" }], [tokeneasyProvider]), /仅支持已接入/);
  assert.match(output.validateDrafts([{ ...draft, billingUnit: "second" }], [tokeneasyProvider]), /按 Token/);
  assert.match(output.validateDrafts([{ ...draft, videoReference: { ...draft.videoReference, maxAudioSeconds: "3" } }], [tokeneasyProvider]), /不支持参考音频输入/);
  assert.match(output.validateDrafts([{ ...draft, videoReference: { ...draft.videoReference, tokenPriceCredits: "0" } }], [tokeneasyProvider]), /输入视频 Token 售价必须大于 0/);
});

test("TokenEasy Flash preset requires a matching enabled relay", async () => {
  const f = await mountModels([], [provider, { ...provider, id: "disabled", baseUrl: "https://api.tokeneasy.com.cn/v1", enabled: false }]);
  const tree = clickPreset(f, "TokenEasy Seedance 2.5 Flash");
  assert.equal(nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.disabled, true);
});

const tokonProvider = { id: "neptune", name: "Neptune", baseUrl: "https://tokon.tech", enabled: true };
const tokonFlashProvider = {
  id: "flash-provider", name: "Tokon Seedance9折Neptune Flash", baseUrl: "https://tokon.tech/v1", enabled: false,
};
const happyWanSeven = { ...tokonFlashProvider, id: "happywan-seven", name: "Tokon HappyWan七折" };
const happyWanEight = { ...tokonFlashProvider, id: "happywan-eight", name: "Tokon HappyWan八折" };
const otherVideoProviders = [
  provider,
  { ...tokonProvider, id: "disabled", enabled: false },
  { ...tokonProvider, id: "proxy", baseUrl: "https://tokon.tech/proxy/v3" },
  { ...tokonProvider, id: "other", baseUrl: "https://tokon.tech.example" },
];

test("Tokon Seedance 2.6 presets save five token tiers and independent video-input rates", async () => {
  const channels = [tokonProvider, provider, happyWanSeven, { ...tokonProvider, id: "image", name: "Tokon 7折Seedream" }];
  const f = await mountModels([], channels);
  let tree = clickPreset(f, "Tokon Seedance 2.6");
  tree = clickPreset(f, "Tokon Seedance 2.6 Flash", tree);
  const field = (label) => nodes(tree, (node) => [node.props?.ariaLabel, node.props?.["aria-label"]].includes(`模型 Tokon Seedance 2.6 ${label}`))[0];
  const options = (label) => Array.from(field(label).props.options, ({ value }) => value);
  assert.deepEqual(options("上游供应商"), ["", tokonProvider.id]);
  assert.deepEqual(options("第 1 档分辨率"), ["720p", "1080p", "4k"]);
  assert.deepEqual(options("Flash 第 1 档分辨率"), ["720p", "1080p"]);
  assert.deepEqual(options("Flash 720p 计费单位"), ["token"]);
  assert.equal(field("720p 添加路由"), undefined);
  assert.match(nodeText(field("参考素材上限")), /30 图 .*10 视频 .*10 音频/);
  assert.match(nodeText(field("Flash 参考素材上限")), /10 图 .*5 视频 .*5 音频/);
  assert.equal(field("Flash 视频参考时长上限").props.max, 30);
  assert.equal(field("最小时长").props.readOnly, true);
  assert.equal(field("Flash 最大时长").props.readOnly, true);
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options?.method === "PUT").options.body);
  assert.deepEqual(saved.map((tier) => [
    tier.upstreamModel, tier.resolutions, tier.tokenCostMicroPerMillion, tier.videoReference.tokenCostMicroPerMillion,
  ]), [
    ["doubao-seedance-2-6", ["720p"], 6_300_000_000, 3_780_000_000],
    ["doubao-seedance-2-6", ["1080p"], 6_930_000_000, 4_140_000_000],
    ["doubao-seedance-2-6", ["4k"], 2_790_000_000, 1_710_000_000],
    ["doubao-seedance-2-6-flash", ["720p"], 2_520_000_000, 1_530_000_000],
    ["doubao-seedance-2-6-flash", ["1080p"], 2_250_000_000, 1_350_000_000],
  ]);
  for (const tier of saved) {
    assert.equal(tier.providerId, tokonProvider.id);
    assert.equal(tier.adapter, "ark");
    assert.equal(tier.billingUnit, "token");
    assert.deepEqual([tier.minDuration, tier.maxDuration, tier.generateAudio], [4, 30, true]);
    assert.deepEqual([tier.videoReference.maxDurationSeconds, tier.videoReference.maxAudioSeconds], [30, 30]);
    for (const rate of [tier, tier.videoReference]) {
      assert.equal(rate.tokenPriceMicroPerMillion, Math.ceil(rate.tokenCostMicroPerMillion * 10 / 7));
    }
  }
  const imported = output.assignFamilyIds(output.draftsFromJson(JSON.stringify(saved)));
  assert.equal(output.validateDrafts(imported, channels), null);
  assert.deepEqual(JSON.parse(JSON.stringify(imported.map(output.toApiModel))), saved);
  const flash = imported.at(-1);
  for (const [patch, expected] of [
    [{ providerId: provider.id }, /Tokon Seedance 视频渠道/],
    [{ providerId: "image" }, /Tokon Seedance 视频渠道/],
    [{ billingUnit: "second" }, /按 Token/],
    [{ resolutions: ["4k"] }, /分辨率/],
    [{ resolutions: ["720p", "1080p"] }, /分辨率/],
    [{ routes: [{ providerId: tokonProvider.id, priority: "1", weight: "1", enabled: true }] }, /单一上游/],
    [{ minDuration: "3" }, /4–30 秒/],
    [{ videoReference: { ...flash.videoReference, maxDurationSeconds: "31" } }, /2–30 秒/],
    [{ videoReference: { ...flash.videoReference, tokenPriceCredits: "0" } }, /售价必须大于 0/],
  ]) assert.match(output.validateDrafts([{ ...flash, ...patch }], channels), expected);
});

test("Tokon Seedance 2.6 reuses the chosen channel and keeps custom tiers when filling gaps", async () => {
  const blocked = await mountModels([], [...otherVideoProviders, { ...happyWanEight, enabled: true }]);
  const rejected = clickPreset(blocked, "Tokon Seedance 2.6 Flash");
  assert.equal(nodes(rejected, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.disabled, true);
  const channels = [tokonProvider, { ...tokonFlashProvider, enabled: true }];
  const fresh = await mountModels([], channels);
  let tree = clickPreset(fresh, "Tokon Seedance 2.6 · Neptune");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await fresh.settle();
  const saved = JSON.parse(fresh.calls.find((call) => call.options?.method === "PUT").options.body);
  const tier = { ...saved[0], id: "custom-720p", tokenPriceMicroPerMillion: 9_900_000_000 };
  tier.videoReference.tokenPriceMicroPerMillion = 5_900_000_000;
  const f = await mountModels([tier], channels);
  tree = clickPreset(f, "Tokon Seedance 2.6");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const filled = JSON.parse(f.calls.find((call) => call.options?.method === "PUT").options.body);
  assert.deepEqual(filled, [tier, ...saved.slice(1)]);
});

test("Tokon Flash can be staged with its dedicated channel and exact second-based prices", async () => {
  const channels = [tokonProvider, tokonFlashProvider];
  const f = await mountModels([], channels);
  let tree = clickPreset(f, "Tokon Seedance 2.5 Flash");
  const flashField = (label) => nodes(tree, (node) => [node.props?.ariaLabel, node.props?.["aria-label"]].includes(`模型 Tokon Seedance 2.5 Flash ${label}`))[0];
  assert.deepEqual(Array.from(flashField("上游供应商").props.options, ({ value }) => value), ["", tokonFlashProvider.id]);
  assert.equal(flashField("480p 添加路由"), undefined);
  assert.deepEqual(Array.from(flashField("720p 计费单位").props.options, ({ value }) => value), ["second"]);
  assert.equal(flashField("720p 售价").props.value, "1.27748572");
  assert.match(nodeText(tree), /参考视频与普通视频使用同档每输出秒价格/);
  assert.equal(flashField("720p 输入视频 Token 售价 credit/1M token"), undefined);
  flashField("720p 售价").props.onChange({ target: { value: "1.3" } });
  tree = clickPreset(f, "Tokon Seedance 2.5", f.render());
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  const flash = saved.filter((tier) => tier.upstreamModel === "seedance-2.5-flash");
  assert.deepEqual(flash.map((tier) => [tier.id, tier.resolutions[0], tier.costMicro, tier.priceMicro]), [
    ["tokon-seedance-2.5-flash-480p", "480p", 39_775_050, 56_821_500],
    ["tokon-seedance-2.5-flash-720p", "720p", 89_424_000, 130_000_000],
  ]);
  for (const tier of flash) {
    assert.equal(tier.providerId, tokonFlashProvider.id);
    assert.equal(tier.adapter, "ark");
    assert.equal(tier.billingUnit ?? "second", "second");
    assert.deepEqual([tier.minDuration, tier.maxDuration, tier.generateAudio], [4, 30, true]);
    assert.deepEqual(tier.videoReference, {
      maxDurationSeconds: 30, maxImages: 8, maxAudioSeconds: 30,
      costMicro: tier.costMicro, priceMicro: tier.priceMicro,
      tokenCostMicroPerMillion: 0, tokenPriceMicroPerMillion: 0,
    });
  }
  assert.equal(saved.filter((tier) => tier.providerId === tokonProvider.id).length, 3);
  const [draft] = output.draftsFromJson(JSON.stringify(flash));
  assert.deepEqual(JSON.parse(JSON.stringify(output.toApiModel(draft))), flash[0]);
  assert.match(output.validateDrafts([{ ...draft, providerId: tokonProvider.id }], channels), /专用视频渠道/);
  assert.match(output.validateDrafts([{ ...draft, routes: [{ providerId: tokonFlashProvider.id, priority: "100", weight: "1", enabled: true }] }], channels), /单一上游供应商/);
  assert.match(output.validateDrafts([{ ...draft, resolutions: ["1080p"] }], channels), /仅支持 480p 或 720p/);
  assert.match(output.validateDrafts([{ ...draft, billingUnit: "token" }], channels), /使用按秒计费/);
});

test("Tokon Flash does not use another Tokon group or a similar origin", async () => {
  const f = await mountModels([], [tokonProvider, { ...tokonFlashProvider, baseUrl: "https://tokon.tech.example/v1" }]);
  const tree = clickPreset(f, "Tokon Seedance 2.5 Flash");
  assert.equal(nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.disabled, true);
});

test("HappyWan and Prime stage isolated seven- and eight-discount presets with independent rates", async () => {
  const channels = [tokonProvider, happyWanSeven, happyWanEight];
  const f = await mountModels([], channels);
  let tree = clickPreset(f, "Tokon HappyWan 七折");
  tree = clickPreset(f, "Tokon HappyWan 八折", tree);
  tree = clickPreset(f, "Tokon HappyWan Prime 七折", tree);
  tree = clickPreset(f, "Tokon HappyWan Prime 八折", tree);
  const field = (label, suffix = "七折") => nodes(tree, (node) => [node.props?.ariaLabel, node.props?.["aria-label"]].includes(`模型 Tokon HappyWan ${suffix} ${label}`))[0];
  for (const suffix of ["七折", "Prime 七折"]) {
    assert.deepEqual(Array.from(field("上游供应商", suffix).props.options, ({ value }) => value), ["", happyWanSeven.id]);
    assert.deepEqual([field("试算时长", suffix).props.min, field("试算时长", suffix).props.max], [4, 45]);
    assert.equal(nodeText(field("原生音频", suffix)), "始终生成");
    assert.equal(nodeText(field("尾帧回传", suffix)), "此渠道不回传");
  }
  for (const suffix of ["八折", "Prime 八折"]) {
    assert.deepEqual(Array.from(field("上游供应商", suffix).props.options, ({ value }) => value), ["", happyWanEight.id]);
    assert.deepEqual([field("试算时长", suffix).props.min, field("试算时长", suffix).props.max], [2, 45]);
    assert.equal(field("原生音频", suffix).props["aria-pressed"], true);
    assert.equal(nodeText(field("尾帧回传", suffix)), "可在画布开启");
  }
  assert.equal(field("视频参考图上限").props.max, 50);
  assert.equal(field("视频参考时长上限").props.max, 45);
  assert.equal(field("视频参考 token 售价"), undefined);
  assert.equal(field("720p 添加路由"), undefined);
  field("视频参考 720p 售价").props.onChange({ target: { value: "0.7" } });
  tree = f.render();
  field("视频参考 720p 成本价").props.onChange({ target: { value: "0" } });
  tree = f.render();
  field("原生音频", "Prime 八折").props.onClick();
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options).options.body);
  const standardPrices = [30_000_000, 60_000_000, 120_000_000];
  const standardSevenCosts = [21_000_000, 42_000_000, 84_000_000];
  const standardEightCosts = [24_000_000, 48_000_000, 96_000_000];
  const primeOutputPrices = [45_000_000, 90_000_000, 180_000_000];
  const primeInputPrices = [27_000_000, 54_000_000, 108_000_000];
  assert.equal(saved.length, 12);
  for (const { upstreamModel, discount, outputCosts, outputPrices, inputCosts, inputPrices } of [
    { upstreamModel: "happywan", discount: 7, outputCosts: standardSevenCosts, outputPrices: standardPrices, inputCosts: [21_000_000, 0, 84_000_000], inputPrices: [30_000_000, 70_000_000, 120_000_000] },
    { upstreamModel: "happywan", discount: 8, outputCosts: standardEightCosts, outputPrices: standardPrices, inputCosts: standardEightCosts, inputPrices: standardPrices },
    { upstreamModel: "happywan-prime", discount: 7, outputCosts: [31_500_000, 63_000_000, 126_000_000], outputPrices: primeOutputPrices, inputCosts: [18_900_000, 37_800_000, 75_600_000], inputPrices: primeInputPrices },
    { upstreamModel: "happywan-prime", discount: 8, outputCosts: [36_000_000, 72_000_000, 144_000_000], outputPrices: primeOutputPrices, inputCosts: [21_600_000, 43_200_000, 86_400_000], inputPrices: primeInputPrices },
  ]) {
    const providerId = discount === 7 ? happyWanSeven.id : happyWanEight.id;
    const rows = saved.filter((tier) => tier.providerId === providerId && tier.upstreamModel === upstreamModel);
    assert.deepEqual(rows.map((tier) => tier.id), ["480p", "720p", "1080p"].map((res) => `tokon-${upstreamModel}-${discount}-${res}`));
    assert.deepEqual(rows.map((tier) => tier.costMicro), outputCosts);
    assert.deepEqual(rows.map((tier) => tier.priceMicro), outputPrices);
    for (const [index, tier] of rows.entries()) {
      assert.equal(tier.adapter, "tokon-happywan");
      assert.deepEqual([tier.minDuration, tier.maxDuration], [discount === 7 ? 4 : 2, 45]);
      assert.equal(tier.generateAudio, !(upstreamModel === "happywan-prime" && discount === 8));
      assert.deepEqual(tier.videoReference, {
        maxDurationSeconds: 45, maxImages: 50, maxAudioSeconds: 45, inputSecondPricing: true,
        costMicro: inputCosts[index], priceMicro: inputPrices[index],
        tokenCostMicroPerMillion: 0, tokenPriceMicroPerMillion: 0,
      });
      const [draft] = output.draftsFromJson(JSON.stringify([tier]));
      assert.deepEqual(JSON.parse(JSON.stringify(output.toApiModel(draft))), tier);
    }
  }
  const draft = output.toDraft(saved[0]);
  assert.match(output.validateDrafts([{ ...draft, providerId: happyWanEight.id }], channels), /对应折扣分组/);
  assert.match(output.validateDrafts([{ ...draft, resolutions: ["1080p"] }], channels), /分辨率须与档位 ID 对应/);
  assert.match(output.validateDrafts([{ ...draft, maxDuration: "46" }], channels), /4–45 秒/);
  assert.match(output.validateDrafts([{ ...draft, minDuration: "3" }], channels), /4–45 秒/);
  assert.match(output.validateDrafts([{ ...draft, upstreamModel: "happywan-prime" }], channels), /与档位 ID 对应的 HappyWan 型号/);
  const foreign = await mountModels([], [tokonProvider, { ...happyWanSeven, baseUrl: "https://tokon.tech.example/v1" }]);
  const rejected = clickPreset(foreign, "Tokon HappyWan 七折");
  assert.equal(nodes(rejected, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.disabled, true);
});

test("Tokon presets keep 2.0 on token and price 2.5 by output second", async () => {
  const f = await mountModels([], [...otherVideoProviders, tokonProvider]);
  let tree = clickPreset(f, "Tokon Seedance 2.0");
  tree = clickPreset(f, "Tokon Seedance 2.5", tree);
  const save = nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0];
  assert.equal(save.props.disabled, false);
  save.props.onClick();
  tree = await f.settle();
  const request = f.calls.find((call) => call.options);
  assert.ok(request, nodes(tree, (node) => node.type === "Notice").map(nodeText).join(" "));
  const saved = JSON.parse(request.options.body);
  const seedance20 = "doubao-seedance-2-0-260128";
  const seedance25 = "doubao-seedance-2-5-260628";
  const tokenTiers = saved.filter((tier) => tier.upstreamModel === seedance20);
  assert.deepEqual(tokenTiers.map((tier) => [
    tier.upstreamModel, tier.resolutions[0], tier.tokenCostMicroPerMillion,
    tier.videoReference?.tokenCostMicroPerMillion,
  ]), [
    [seedance20, "480p", 4_140_000_000, 2_520_000_000],
    [seedance20, "720p", 4_140_000_000, 2_520_000_000],
    [seedance20, "1080p", 4_590_000_000, 2_790_000_000],
    [seedance20, "4k", 2_340_000_000, 1_440_000_000],
  ]);
  for (const tier of saved) {
    assert.equal(tier.providerId, tokonProvider.id);
    assert.equal(tier.adapter, "ark");
  }
  for (const tier of tokenTiers) {
    assert.equal(tier.billingUnit, "token");
    for (const rate of [tier, tier.videoReference]) {
      assert.ok(Math.abs(rate.tokenPriceMicroPerMillion - rate.tokenCostMicroPerMillion / 0.7) < 1);
    }
  }
  const secondTiers = saved.filter((tier) => tier.upstreamModel === seedance25);
  assert.deepEqual(secondTiers.map((tier) => [tier.resolutions[0], tier.costMicro, tier.priceMicro]), [
    ["480p", 60_000_000, 90_000_000],
    ["720p", 136_000_000, 200_000_000],
    ["1080p", 339_000_000, 500_000_000],
  ]);
  for (const tier of secondTiers) {
    assert.equal(tier.billingUnit ?? "second", "second");
    assert.equal(tier.priceVersion, "v2");
    assert.equal(tier.videoReference.maxDurationSeconds, 30);
    assert.equal(tier.videoReference.maxImages, 8);
    assert.equal(tier.videoReference.costMicro, tier.costMicro);
    assert.equal(tier.videoReference.priceMicro, tier.priceMicro);
    assert.equal(tier.tokenPriceMicroPerMillion, undefined);
    assert.equal(tier.videoReference.tokenPriceMicroPerMillion, 0);
  }
});

function tokonLegacyTier(resolution) {
  return {
    ...model,
    id: `tokon-seedance-2.5-${resolution}`,
    name: `Tokon Seedance 2.5 ${resolution}`,
    upstreamModel: "doubao-seedance-2-5-260628",
    providerId: tokonProvider.id,
    resolutions: [resolution],
    costMicro: 0,
    priceMicro: 0,
    billingUnit: "token",
    tokenCostMicroPerMillion: 6_300_000_000,
    tokenPriceMicroPerMillion: 9_000_000_000,
    videoReference: { ...capability, maxDurationSeconds: 30, maxAudioSeconds: 12 },
  };
}

test("Tokon reference pricing follows the selected tier and keeps legacy token overrides editable", async () => {
  const f = await mountModels([], [tokonProvider]);
  let tree = clickPreset(f, "Tokon Seedance 2.5");
  assert.match(nodeText(tree), /参考视频与普通视频使用同档每输出秒价格/);
  assert.doesNotMatch(nodeText(tree), /输入视频 Token 成本|Token 毛利|旧按秒口径/);
  const legacy = tokonLegacyTier("720p");
  const migrated = { ...tokonLegacyTier("480p"), billingUnit: "second", tokenPriceMicroPerMillion: 0, tokenCostMicroPerMillion: 0, costMicro: 60_000_000, priceMicro: 90_000_000, videoReference: { ...legacy.videoReference, tokenPriceMicroPerMillion: 0, tokenCostMicroPerMillion: 0 } };
  const mixed = { ...tokonLegacyTier("1080p"), billingUnit: "second", tokenPriceMicroPerMillion: 0, tokenCostMicroPerMillion: 0, costMicro: 339_000_000, priceMicro: 500_000_000 };
  const existing = await mountModels([migrated, legacy, mixed], [tokonProvider]);
  tree = existing.render();
  const input = (label) => nodes(tree, (node) => node.props?.["aria-label"] === label)[0];
  assert.equal(input("模型 Tokon Seedance 2.5 480p 输入视频 Token 成本 credit/1M token"), undefined);
  for (const resolution of ["720p", "1080p"]) {
    assert.ok(input(`模型 Tokon Seedance 2.5 ${resolution} 输入视频 Token 成本 credit/1M token`));
    input(`预览 ${resolution} 档`).props.onChange();
    tree = existing.render();
    assert.ok(input("模型 Tokon Seedance 2.5 视频参考 token 售价"));
  }
  input("模型 Tokon Seedance 2.5 视频参考 token 售价").props.onChange({target:{value:"7"}});
  tree = existing.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await existing.settle();
  const saved = JSON.parse(existing.calls.find((call) => call.options?.method === "PUT").options.body);
  assert.deepEqual(saved.map((tier) => tier.videoReference.tokenPriceMicroPerMillion), [0, capability.tokenPriceMicroPerMillion, 700_000_000]);
});

test("switching only one Tokon tier to seconds removes both token rates and preserves its reference capabilities", async () => {
  const f = await mountModels([tokonLegacyTier("480p"), tokonLegacyTier("720p")], [tokonProvider]);
  let tree = f.render();
  const field = (label) => nodes(tree, (node) => [node.props?.ariaLabel, node.props?.["aria-label"]].includes(`模型 Tokon Seedance 2.5 480p ${label}`))[0];
  field("计费单位").props.onChange("second");
  tree = f.render();
  field("成本价").props.onChange({ target: { value: "0.6" } });
  field("售价").props.onChange({ target: { value: "0.9" } });
  tree = f.render();
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  tree = await f.settle();
  const request = f.calls.find((call) => call.options?.method === "PUT");
  assert.ok(request, nodes(tree, (node) => node.type === "Notice").map(nodeText).join(" "));
  const [converted, legacy] = JSON.parse(request.options.body);
  assert.equal(converted.tokenCostMicroPerMillion, undefined);
  assert.equal(converted.tokenPriceMicroPerMillion, undefined);
  assert.equal(converted.videoReference.tokenCostMicroPerMillion, 0);
  assert.equal(converted.videoReference.tokenPriceMicroPerMillion, 0);
  assert.equal(converted.videoReference.maxAudioSeconds, 12);
  assert.equal(converted.videoReference.costMicro, 60_000_000);
  assert.equal(converted.videoReference.priceMicro, 90_000_000);
  assert.equal(legacy.billingUnit, "token");
  assert.equal(legacy.tokenPriceMicroPerMillion, 9_000_000_000);
  assert.equal(legacy.videoReference.tokenPriceMicroPerMillion, capability.tokenPriceMicroPerMillion);
});

test("filling a partial Tokon family keeps the old SKU and prices only its new SKUs by second", async () => {
  const legacy = tokonLegacyTier("480p");
  const f = await mountModels([legacy], [tokonProvider]);
  const tree = clickPreset(f, "Tokon Seedance 2.5");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options?.method === "PUT").options.body);
  assert.equal(saved.length, 3);
  assert.equal(saved[0].billingUnit, "token");
  assert.equal(saved[0].tokenPriceMicroPerMillion, legacy.tokenPriceMicroPerMillion);
  assert.equal(saved[0].videoReference.tokenPriceMicroPerMillion, legacy.videoReference.tokenPriceMicroPerMillion);
  for (const tier of saved.slice(1)) {
    assert.equal(tier.billingUnit ?? "second", "second");
    assert.equal(tier.priceVersion, legacy.priceVersion);
    assert.equal(tier.tokenPriceMicroPerMillion, undefined);
    assert.equal(tier.videoReference.maxAudioSeconds, 12);
    assert.equal(tier.videoReference.maxImages, legacy.videoReference.maxImages);
    assert.equal(tier.videoReference.tokenPriceMicroPerMillion, 0);
    assert.equal(tier.videoReference.priceMicro, tier.priceMicro);
  }
  assert.deepEqual(saved.slice(1).map((tier) => [tier.costMicro, tier.priceMicro]), [[136_000_000, 200_000_000], [339_000_000, 500_000_000]]);
});

test("editing one legacy per-second model validates stale top-level token fields separately from reference token pricing", () => {
  const draft = validDraft();
  assert.equal(output.validateDrafts([draft], [provider]), null);
  assert.match(output.validateDrafts([{ ...draft, tokenPriceCredits: "20" }], [provider]), /按 Token.*普通 Token/);
});

test("a partial family with mixed reference billing can save new second-priced tiers and retain the existing override", async () => {
  const existing = { ...tokonLegacyTier("480p"), billingUnit: "second", costMicro: 50_000_000, priceMicro: 75_000_000, tokenCostMicroPerMillion: 0, tokenPriceMicroPerMillion: 0 };
  const f = await mountModels([existing], [tokonProvider]);
  const tree = clickPreset(f, "Tokon Seedance 2.5");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await f.settle();
  const saved = JSON.parse(f.calls.find((call) => call.options?.method === "PUT").options.body);
  assert.equal(saved[0].videoReference.tokenPriceMicroPerMillion, capability.tokenPriceMicroPerMillion);
  assert.deepEqual(saved.slice(1).map((tier) => [tier.priceMicro, tier.videoReference.priceMicro, tier.videoReference.tokenPriceMicroPerMillion]), [
    [200_000_000, 200_000_000, 0], [500_000_000, 500_000_000, 0],
  ]);
});

test("Tokon presets require an enabled Tokon video provider even when Ark is enabled", async () => {
  const f = await mountModels([model], otherVideoProviders);
  let tree = clickPreset(f, "Tokon Seedance 2.0");
  tree = clickPreset(f, "Tokon Seedance 2.5", tree);
  assert.match(nodeText(tree), /1 个上游模型/);
  const save = nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0];
  assert.equal(save.props.disabled, true);
  assert.equal(f.calls.some((call) => call.options), false);
});

test("Tokon presets support v1 and legacy video prefixes", async () => {
  for (const prefix of ["/v1/", "/api/v3/"]) {
    const f = await mountModels([], [{ ...tokonProvider, baseUrl: "https://tokon.tech" + prefix }]);
    const tree = clickPreset(f, "Tokon Seedance 2.5");
    const save = nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0];
    assert.equal(save.props.disabled, false);
    save.props.onClick();
    await f.settle();
    assert.equal(JSON.parse(f.calls.find((call) => call.options).options.body).length, 3);
  }
});

test("shared Tokon origin requires a channel choice and missing tiers reuse the existing binding", async () => {
  const channels = [{ ...tokonProvider, id: "opc", name: "OPC" }, tokonProvider];
  const fresh = await mountModels([], channels);
  let tree = clickPreset(fresh, "Tokon Seedance 2.5 · Neptune");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await fresh.settle();
  const created = JSON.parse(fresh.calls.find((call) => call.options).options.body);
  assert.equal(created.length, 3);
  assert.ok(created.every((tier) => tier.providerId === "neptune"));

  const partial = await mountModels(created.slice(0, 1), channels);
  tree = clickPreset(partial, "Tokon Seedance 2.5");
  nodes(tree, (node) => node.type === "button" && nodeText(node) === "保存配置")[0].props.onClick();
  await partial.settle();
  assert.deepEqual(JSON.parse(partial.calls.find((call) => call.options).options.body), created);
});

test("Seedream 5.5 saves and round trips input and pixel-tier prices", async()=>{
  const f=await mountModels([]);
  let tree=clickPreset(f,"Seedream 5.5");
  nodes(tree,(node)=>node.type==="button"&&nodeText(node)==="保存配置")[0].props.onClick();
  await f.settle();
  const saved=JSON.parse(f.calls.find((call)=>call.options).options.body);
  assert.equal(saved[0].upstreamModel,"doubao-seedream-5-5-261028");
  assert.deepEqual(saved[0].imagePricing,{inputPriceMicro:7_142_900,inputCostMicro:5_000_000,outputTiers:[{maxPixels:2_610_000,priceMicro:18_571_500,costMicro:13_000_000},{maxPixels:4_630_000,priceMicro:32_857_200,costMicro:23_000_000}]});
  const imported=output.draftsFromJson(JSON.stringify(saved));
  assert.deepEqual(JSON.parse(JSON.stringify(output.toApiModel(imported[0]).imagePricing)),saved[0].imagePricing);
  assert.equal(output.validateDrafts(imported,[provider]),null);
  assert.throws(()=>output.draftsFromJson(JSON.stringify([{...saved[0],imagePricing:{}}])),/图片像素计价/);
});
