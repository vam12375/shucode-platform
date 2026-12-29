import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { runInNewContext } from "node:vm";
import * as credits from "@shucode-platform/contracts/credits";
import ts from "typescript";
import * as reconciliation from "../src/media-reconciliation.ts";
import {
  defaultReconciliationOutcome,
  hasAsyncImageReconciliation,
  outputSecondsReconciliationProvider,
  isReconciliationOutcomeForStage,
  pendingMediaChargeMicro,
  reconciliationOptionsForStage,
  reconciliationValueLabel,
  reconciliationValuePlaceholder,
} from "../src/media-reconciliation.ts";

test("image stage defaults to image recovery and never offers a video task ID", () => {
  const options = reconciliationOptionsForStage("image");
  assert.equal(defaultReconciliationOutcome("image"), "image_result");
  assert.deepEqual(options.map(({ value }) => value), ["image_result", "not_accepted"]);
  assert.equal(isReconciliationOutcomeForStage("image", "image_result"), true);
  assert.equal(isReconciliationOutcomeForStage("image", "video_task"), false);
});

test("video stage defaults to video recovery and never offers an image result URL", () => {
  const options = reconciliationOptionsForStage("video");
  assert.equal(defaultReconciliationOutcome("video"), "video_task");
  assert.deepEqual(options.map(({ value }) => value), [
    "video_task",
    "video_usage",
    "not_accepted",
  ]);
  assert.equal(isReconciliationOutcomeForStage("video", "video_task"), true);
  assert.equal(isReconciliationOutcomeForStage("video", "video_usage"), true);
  assert.equal(isReconciliationOutcomeForStage("video", "image_result"), false);
});

test("unknown stage has no default or recovery options and cannot close a request identity", () => {
  for (const stage of [undefined, "", "other"]) {
    assert.equal(defaultReconciliationOutcome(stage), "");
    assert.deepEqual(reconciliationOptionsForStage(stage), []);
    assert.equal(isReconciliationOutcomeForStage(stage, "not_accepted"), false);
  }
});

test("narration recovery only accepts verified audio or explicit non-admission", () => {
  assert.equal(defaultReconciliationOutcome("narration"), "narration_result");
  assert.deepEqual(reconciliationOptionsForStage("narration").map(({ value }) => value), ["narration_result", "narration_not_accepted"]);
  assert.equal(isReconciliationOutcomeForStage("narration", "video_task"), false);
  assert.equal(isReconciliationOutcomeForStage("narration", "not_accepted"), false);
  assert.equal(isReconciliationOutcomeForStage("video", "narration_result"), false);
  assert.equal(reconciliationValueLabel("narration_result"), "全片独白音频 URL");
});

test("recovery fields are labeled for the selected upstream result", () => {
  assert.equal(reconciliationValueLabel("image_result"), "图片结果 URL");
  assert.equal(reconciliationValuePlaceholder("image_result"), "可直接下载的图片结果地址");
  assert.equal(reconciliationValueLabel("video_task"), "视频 Task ID");
  assert.equal(reconciliationValuePlaceholder("video_task"), "供应商返回的视频任务 ID");
});

test("media reconciliation restores a locked stage price without treating it as a balance hold", () => {
  assert.equal(pendingMediaChargeMicro({ pendingChargeMicro: 125000, reservedMicro: 999999 }), 125000);
  assert.equal(pendingMediaChargeMicro({ reservedMicro: 75000 }), 75000);
  assert.equal(pendingMediaChargeMicro({ pendingChargeMicro: 0, reservedMicro: 75000 }), 75000);
  assert.equal(pendingMediaChargeMicro({}), 0);
  assert.equal(reconciliationOptionsForStage("image").find(({ value }) => value === "not_accepted").label, "确认未受理，零扣关闭");
});

test("only an exact frozen ToAPIs image SKU enables asynchronous image recovery", () => {
  const frozen = { id: "image-sku", kind: "image", adapter: "toapis", upstreamModel: "gpt-image-2" };
  for (const upstreamModel of ["gemini-nano-banana-3", "gpt-image-2", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst"]) {
    assert.equal(hasAsyncImageReconciliation({ brief: { imageModel: frozen.id }, models: [{ ...frozen, upstreamModel }] }), true);
    assert.equal(hasAsyncImageReconciliation({ canvas: { kind: "image", modelId: frozen.id }, models: [{ ...frozen, upstreamModel }] }), true);
  }
  for (const patch of [
    { adapter: "ark" }, { adapter: undefined }, { kind: "video" },
    { upstreamModel: "gpt-image-2.5" }, { upstreamModel: "gpt-image-2.5-flare-official" },
    { id: "another-sku" },
  ]) assert.equal(hasAsyncImageReconciliation({ brief: { imageModel: frozen.id }, models: [{ ...frozen, ...patch }] }), false);
  assert.equal(hasAsyncImageReconciliation({ brief: { imageModel: frozen.id } }), false);
  assert.equal(hasAsyncImageReconciliation({ models: [frozen] }), false);
  assert.equal(hasAsyncImageReconciliation({ canvas: { kind: "video", modelId: frozen.id }, brief: { imageModel: frozen.id }, models: [frozen] }), false);
  assert.equal(hasAsyncImageReconciliation({ brief: { imageModel: "ark-image" }, models: [frozen, { ...frozen, id: "ark-image", adapter: "ark" }] }), false);
});

const outputSecondsModels = [
  ["ToAPIs", { id: "magi-sku", kind: "video", adapter: "toapis", upstreamModel: "magi-2" }],
  ["Tokon", { id: "tokon-flash-sku", kind: "video", adapter: "ark", upstreamModel: "seedance-2.5-flash" }],
];

test("only the exact frozen MAGI-2 and Tokon Flash video SKUs use output-second reconciliation", () => {
  for (const [provider, model] of outputSecondsModels) {
    const brief = { videoModel: model.id };
    assert.equal(outputSecondsReconciliationProvider({ brief, models: [model] }), provider);
    assert.equal(outputSecondsReconciliationProvider({ canvas: { kind: "video", modelId: model.id }, models: [model] }), provider);
    assert.equal(outputSecondsReconciliationProvider({ agentGeneration: { kind: "video", modelId: model.id }, models: [model] }), provider);
    for (const invalid of [
      { adapter: model.adapter === "ark" ? "toapis" : "ark" },
      { upstreamModel: "doubao-seedance-2-5-flash-261115" },
      { kind: "image" }, { id: "another-sku" },
    ]) assert.equal(outputSecondsReconciliationProvider({ brief, models: [{ ...model, ...invalid }] }), undefined);
  }
  assert.equal(reconciliationValueLabel("video_usage", true), "供应商确认的实际输出秒数");
  assert.equal(reconciliationValuePlaceholder("video_usage", true), "例如 5（4–30 秒）");
});

test("asynchronous image task recovery preserves result URL and stage boundaries", () => {
  assert.equal(defaultReconciliationOutcome("image", true), "image_task");
  assert.deepEqual(reconciliationOptionsForStage("image", true).map(({ value }) => value), ["image_task", "image_result", "not_accepted"]);
  assert.equal(isReconciliationOutcomeForStage("image", "image_task", true), true);
  assert.equal(isReconciliationOutcomeForStage("image", "image_task"), false);
  assert.equal(isReconciliationOutcomeForStage("image", "image_result", true), true);
  assert.equal(isReconciliationOutcomeForStage("video", "image_task", true), false);
  assert.equal(isReconciliationOutcomeForStage(undefined, "image_task", true), false);
  assert.equal(defaultReconciliationOutcome("video", true), "video_task");
  assert.deepEqual(reconciliationOptionsForStage(undefined, true), []);
  assert.equal(reconciliationValueLabel("image_task"), "图片 Task ID");
  assert.equal(reconciliationValuePlaceholder("image_task"), "供应商返回的图片任务 ID");
});

const pageSource = await readFile(new URL("../src/pages/MediaReconciliation.tsx", import.meta.url), "utf8");
const pageCompiled = ts.transpileModule(pageSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2022 },
}).outputText;

async function mountProject(project) {
  const states = new Map();
  const effects = [];
  const calls = [];
  let context;
  const jsx = (type, props) => ({ type, props });
  const output = {};
  runInNewContext(pageCompiled, {
    exports: output,
    window: { addEventListener() {}, removeEventListener() {} },
    require(name) {
      if (name === "@shucode-platform/contracts/credits") return credits;
      if (name === "react/jsx-runtime") return { jsx, jsxs: jsx };
      if (name === "react") return {
        useState(initial) {
          const state = context;
          const index = state.cursor++;
          if (!(index in state.slots)) state.slots[index] = typeof initial === "function" ? initial() : initial;
          return [state.slots[index], (value) => { state.slots[index] = typeof value === "function" ? value(state.slots[index]) : value; }];
        },
        useCallback(callback) { return callback; },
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
        return options ? project : [project];
      } };
      if (name === "../components/Feedback.js") return { toastOk() {} };
      if (name === "../components/Select.js") return { Select: "Select" };
      if (name === "../components/StatusChip.js") return { Chip: "Chip", Notice: "Notice" };
      if (name === "../media-reconciliation.js") return reconciliation;
      if (name === "../time.js") return { formatShanghaiTime: (value) => value };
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
    const tree = expand(jsx(output.MediaReconciliation, {}));
    effects.splice(0).forEach((effect) => effect());
    return tree;
  }
  const settle = async () => { await new Promise(setImmediate); return render(); };
  render();
  await settle();
  return { render, settle, calls };
}

function nodes(tree, predicate) {
  if (Array.isArray(tree)) return tree.flatMap((node) => nodes(node, predicate));
  if (!tree || typeof tree !== "object") return [];
  return [...(predicate(tree) ? [tree] : []), ...nodes(tree.props?.children, predicate)];
}

function nodeText(tree) {
  if (Array.isArray(tree)) return tree.map(nodeText).join("");
  if (!tree || typeof tree !== "object") return tree ?? "";
  return nodeText(tree.props?.children);
}

const projectFixture = () => ({
  id: "project-fixture", teamId: "team-fixture", version: 7, status: "reconciliation_required",
  brief: { product: "测试图片", imageModel: "image-sku", videoModel: "video-sku", resolution: "720p", duration: 5 },
  models: [{ id: "image-sku", kind: "image", adapter: "toapis", upstreamModel: "gpt-image-2" }],
  shots: [{ status: "reconciliation_required", stage: "image", attempt: 1, pendingChargeMicro: 100000 }],
  updatedAt: "2026-10-25T01:00:00Z", quoteMicro: 100000,
});

test("the drawer submits an image task only for its frozen asynchronous model", async () => {
  const project = { ...projectFixture(), canvas: { kind: "image", modelId: "image-sku" } };
  project.brief.imageModel = "";
  const ui = await mountProject(project);
  nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
  let tree = ui.render();
  const select = nodes(tree, (node) => node.type === "Select")[0];
  assert.equal(select.props.value, "image_task");
  assert.deepEqual(select.props.options.map(({ value }) => value), ["image_task", "image_result", "not_accepted"]);
  assert.match(nodeText(tree), /图片 Task ID/);
  nodes(tree, (node) => node.type === "input")[0].props.onChange({ target: { value: "task_img_fixture" } });
  nodes(tree, (node) => node.type === "textarea")[0].props.onChange({ target: { value: "已核实供应商受理" } });
  tree = ui.render();
  nodes(tree, (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
  await ui.settle();
  const call = ui.calls.find(({ options }) => options);
  assert.equal(call.path, "/media/projects/team-fixture/project-fixture/reconcile");
  assert.deepEqual(JSON.parse(call.options.body), {
    version: 7, shot: 0, outcome: "image_task", value: "task_img_fixture", tokens: 0, reason: "已核实供应商受理",
  });
});

for (const imageTaskId of [undefined, "tsk_img_accepted"]) {
  test(`Nano Banana 3 restores all outputs from the original task (${imageTaskId ?? "unknown"})`, async () => {
    const project = projectFixture();
    project.models[0].upstreamModel = "gemini-nano-banana-3";
    project.shots[0].imageTaskId = imageTaskId;
    const ui = await mountProject(project);
    nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
    const tree = ui.render();
    const select = nodes(tree, (node) => node.type === "Select")[0].props;
    assert.equal(select.value, "image_task");
    assert.deepEqual(select.options.map(({ value }) => value), imageTaskId ? ["image_task"] : ["image_task", "not_accepted"]);
    assert.match(nodeText(tree), /全部结果/);
    const input = nodes(tree, (node) => node.type === "input")[0].props;
    assert.equal(input.readOnly, Boolean(imageTaskId));
    input.onChange?.({ target: { value: "tsk_img_recovered" } });
    nodes(tree, (node) => node.type === "textarea")[0].props.onChange({ target: { value: "已核实原任务" } });
    const submit = () => nodes(ui.render(), (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
    select.onChange("image_result");
    submit();
    await ui.settle();
    assert.equal(ui.calls.some(({ options }) => options), false);
    select.onChange("image_task");
    submit();
    await ui.settle();
    const call = ui.calls.find(({ options }) => options);
    assert.deepEqual(JSON.parse(call.options.body), {
      version: 7, shot: 0, outcome: "image_task", value: imageTaskId ?? "tsk_img_recovered", tokens: 0, reason: "已核实原任务",
    });
  });
}

test("the Ark drawer rejects a forged image_task selection before submitting", async () => {
  const project = projectFixture();
  project.models[0].adapter = "ark";
  const ui = await mountProject(project);
  nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
  let tree = ui.render();
  const select = nodes(tree, (node) => node.type === "Select")[0];
  assert.equal(select.props.value, "image_result");
  assert.deepEqual(select.props.options.map(({ value }) => value), ["image_result", "not_accepted"]);
  select.props.onChange("image_task");
  tree = ui.render();
  nodes(tree, (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
  tree = await ui.settle();
  assert.equal(ui.calls.some(({ options }) => options), false);
  assert.match(nodeText(tree), /核对结果与阶段不匹配/);
});

test("unknown narration renders one full-film row and submits through the root reconcile path", async () => {
  const project = projectFixture();
  project.status = "failed";
  project.narration = { status: "unknown", requestId: "speech-request-fixture" };
  project.shots = [{ status: "pending" }, { status: "succeeded" }];
  const ui = await mountProject(project);
  const buttons = nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对");
  assert.equal(buttons.length, 1);
  assert.match(nodeText(ui.render()), /全片独白/);
  buttons[0].props.onClick();
  let tree = ui.render();
  assert.match(nodeText(tree), /speech-request-fixture/);
  const select = nodes(tree, (node) => node.type === "Select")[0];
  assert.equal(select.props.value, "narration_result");
  nodes(tree, (node) => node.type === "input")[0].props.onChange({ target: { value: "https://media.example.test/confirmed.wav" } });
  nodes(tree, (node) => node.type === "textarea")[0].props.onChange({ target: { value: "已核实同一配音请求结果" } });
  tree = ui.render();
  nodes(tree, (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
  await ui.settle();
  const call = ui.calls.find(({ options }) => options);
  assert.deepEqual(JSON.parse(call.options.body), {
    version: 7, shot: -1, outcome: "narration_result", value: "https://media.example.test/confirmed.wav", tokens: 0, reason: "已核实同一配音请求结果",
  });
});

test("confirmed non-admission offers no audio field and never invokes generation", async () => {
  const project = projectFixture();
  project.narration = { status: "submitting", requestId: "speech-request-fixture" };
  project.shots = [{ status: "pending" }];
  const ui = await mountProject(project);
  nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
  nodes(ui.render(), (node) => node.type === "input")[0].props.onChange({ target: { value: "https://media.example.test/previous.wav" } });
  nodes(ui.render(), (node) => node.type === "Select")[0].props.onChange("narration_not_accepted");
  let tree = ui.render();
  assert.equal(nodes(tree, (node) => node.type === "input").length, 0);
  assert.match(nodeText(tree), /不会在此自动发起配音/);
  nodes(tree, (node) => node.type === "textarea")[0].props.onChange({ target: { value: "已核实供应商没有受理" } });
  tree = ui.render();
  nodes(tree, (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
  await ui.settle();
  const changes = ui.calls.filter(({ options }) => options);
  assert.equal(changes.length, 1);
  assert.equal(JSON.parse(changes[0].options.body).outcome, "narration_not_accepted");
  assert.equal(JSON.parse(changes[0].options.body).value, "");
});

test("delivered video remains available for verified usage only", async () => {
  const project = projectFixture();
  project.status = "completed";
  project.shots = [
    { status: "succeeded", stage: "video", outputAssetId: "original", usagePending: true },
    { status: "succeeded", stage: "video", outputAssetId: "settled" },
  ];
  const ui = await mountProject(project);
  const buttons = nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对");
  assert.equal(buttons.length, 1);
  buttons[0].props.onClick();
  let tree = ui.render();
  const select = nodes(tree, (node) => node.type === "Select")[0];
  assert.equal(select.props.value, "video_usage");
  assert.deepEqual(Array.from(select.props.options, (option) => option.value), ["video_usage"]);
  assert.match(nodeText(tree), /已交付/);
  nodes(tree, (node) => node.type === "input")[0].props.onChange({ target: { value: "123" } });
  nodes(tree, (node) => node.type === "textarea")[0].props.onChange({ target: { value: "已经核实本次任务用量" } });
  tree = ui.render();
  nodes(tree, (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
  await ui.settle();
  const call = ui.calls.find(({ options }) => options);
  assert.deepEqual(JSON.parse(call.options.body), {
    version: 7, shot: 0, outcome: "video_usage", value: "", tokens: 123, reason: "已经核实本次任务用量",
  });
});

for (const [provider, model] of outputSecondsModels) {
  test(`${provider} ${model.upstreamModel} recovery records actual output seconds`, async () => {
    const project = projectFixture();
    project.status = "reconciliation_required";
    if (provider === "Tokon") {
      project.brief = { product: "", videoModel: "", resolution: "", duration: 0 };
      project.agentGeneration = { kind: "video", modelId: model.id, resolution: "720p", duration: 15 };
    } else {
      project.brief.videoModel = model.id;
    }
    project.models = [model];
    project.shots = [{ status: "reconciliation_required", stage: "video", error: "provider_usage_missing" }];
    const ui = await mountProject(project);
    nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
    let tree = ui.render();
    const select = nodes(tree, (node) => node.type === "Select")[0];
    assert.deepEqual(Array.from(select.props.options, (option) => option.value), ["video_usage"]);
    assert.match(nodeText(tree), new RegExp(`${provider} 确认的实际输出秒数`));
    if (provider === "Tokon") assert.match(nodeText(tree), /tokon-flash-sku · 720p · 15s/);
    const input = nodes(tree, (node) => node.type === "input")[0];
    assert.deepEqual([input.props.min, input.props.max], [4, 30]);
    input.props.onChange({ target: { value: "31" } });
    const reason = `已核实 ${provider} 输出秒数`;
    nodes(tree, (node) => node.type === "textarea")[0].props.onChange({ target: { value: reason } });
    const submit = () => nodes(ui.render(), (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
    submit();
    tree = await ui.settle();
    assert.match(nodeText(tree), /4–30 的整数/);
    assert.equal(ui.calls.some(({ options }) => options), false);
    nodes(tree, (node) => node.type === "input")[0].props.onChange({ target: { value: "7" } });
    submit();
    await ui.settle();
    const call = ui.calls.find(({ options }) => options);
    assert.deepEqual(JSON.parse(call.options.body), {
      version: 7, shot: 0, outcome: "video_usage", value: "", tokens: 0, outputSeconds: 7, reason,
    });
  });
}

for (const upstreamModel of ["happywan", "happywan-prime"]) {
  test(`${upstreamModel} requires both actual durations including explicit zero without input video`, async () => {
    const project = projectFixture();
    project.status = "reconciliation_required";
    const id = `tokon-${upstreamModel}-8-720p`;
    project.brief.videoModel = id;
    project.models = [{ id, kind: "video", adapter: "tokon-happywan", upstreamModel }];
    project.shots = [{ status: "reconciliation_required", stage: "video", error: "provider_usage_missing" }];
    const ui = await mountProject(project);
    nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
    const tree = ui.render();
    const select = nodes(tree, (node) => node.type === "Select")[0];
    assert.deepEqual(Array.from(select.props.options, (option) => option.value), ["video_usage"]);
    const [input, output] = nodes(tree, (node) => node.type === "input");
    assert.deepEqual([input.props.min, input.props.max, input.props.value], [0, 45000, ""]);
    assert.deepEqual([output.props.min, output.props.max], [2000, 45000]);
    const reason = "已核实未使用输入视频";
    output.props.onChange({ target: { value: "43210" } });
    nodes(tree, (node) => node.type === "textarea")[0].props.onChange({ target: { value: reason } });
    const submit = () => nodes(ui.render(), (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
    submit();
    assert.equal(ui.calls.some(({ options }) => options), false);
    input.props.onChange({ target: { value: "0" } });
    submit();
    await ui.settle();
    const call = ui.calls.find(({ options }) => options);
    assert.deepEqual(JSON.parse(call.options.body), {
      version: 7, shot: 0, outcome: "video_usage", value: "", tokens: 0, inputMilliseconds: 0, outputMilliseconds: 43210, reason,
    });
  });
}

test("accepted batch audio uses original milliseconds and cannot be closed as unaccepted", async () => {
  const project = projectFixture();
  project.agentGeneration = { entry: "batch", kind: "audio", modelId: "sound", duration: 30 };
  project.shots = [{ status: "reconciliation_required", stage: "audio", audioRequestId: "audio-fixture", resultUrl: "https://media.example.test/result.wav", error: "provider_usage_missing" }];
  const ui = await mountProject(project);
  nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
  let tree = ui.render();
  assert.deepEqual(nodes(tree, (node) => node.type === "Select")[0].props.options.map(({ value }) => value), ["audio_result"]);
  assert.match(nodeText(tree), /audio-fixture/);
  assert.match(nodeText(tree), /批量成片 · project-fixture/);
  assert.match(nodeText(tree), /核对 Seed Audio/);
  assert.doesNotMatch(nodeText(tree), /批量音轨|media\.example\.test/);
  assert.equal(nodes(tree, (node) => node.type === "input" && node.props.type === "url")[0].props.required, false);
  nodes(tree, (node) => node.type === "input" && node.props.type === "number")[0].props.onChange({target:{value:"1234"}});
  nodes(tree, (node) => node.type === "textarea")[0].props.onChange({target:{value:"已核实供应商时长"}});
  tree = ui.render();
  nodes(tree, (node) => node.type === "form")[0].props.onSubmit({preventDefault(){}});
  await ui.settle();
  const call = ui.calls.find(({options}) => options);
  assert.deepEqual(JSON.parse(call.options.body), {version:7, shot:0, outcome:"audio_result", value:"", tokens:0, audioDurationMs:1234, reason:"已核实供应商时长"});
  assert.equal(hasAsyncImageReconciliation({agentGeneration:{entry:"batch",kind:"image",modelId:"image-sku"},models: projectFixture().models}),true);
});

test("standalone Seed Audio with a request ID and no remaining URL requires a replacement WAV", async () => {
  const project = projectFixture();
  project.agentGeneration = { entry: "audio", kind: "audio", modelId: "sound" };
  project.shots = [{ status: "reconciliation_required", stage: "audio", audioRequestId: "standalone-request" }];
  const ui = await mountProject(project);
  const row = nodes(ui.render(), (node) => node.type === "tbody")[0];
  assert.match(nodeText(row), /独立音频/);
  assert.match(nodeText(row), /Seed Audio/);
  assert.doesNotMatch(nodeText(row), /镜头|批量/);
  nodes(row, (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
  const drawer = () => nodes(ui.render(), (node) => node.type === "aside")[0];
  assert.match(nodeText(drawer()), /独立音频 · project-fixture/);
  assert.match(nodeText(drawer()), /请填写新的 WAV 原件地址/);
  assert.doesNotMatch(nodeText(drawer()), /批量音轨|镜头|720p|5s/);
  assert.deepEqual(nodes(drawer(), (node) => node.type === "Select")[0].props.options.map(({ value }) => value), ["audio_result"]);
  const input = (type) => nodes(drawer(), (node) => node.type === "input" && node.props.type === type)[0].props;
  assert.equal(input("url").required, true);
  input("number").onChange({ target: { value: "2195" } });
  nodes(drawer(), (node) => node.type === "textarea")[0].props.onChange({ target: { value: "已核实原始计费时长" } });
  const submit = () => nodes(drawer(), (node) => node.type === "form")[0].props.onSubmit({ preventDefault() {} });
  submit();
  await ui.settle();
  assert.equal(ui.calls.some(({ options }) => options), false);
  const url = "https://media.example.test/new.wav";
  input("url").onChange({ target: { value: url } });
  submit();
  await ui.settle();
  const call = ui.calls.find(({ options }) => options);
  assert.equal(call.path, "/media/projects/team-fixture/project-fixture/reconcile");
  assert.deepEqual(JSON.parse(call.options.body), {
    version: 7, shot: 0, outcome: "audio_result", value: url, tokens: 0, audioDurationMs: 2195, reason: "已核实原始计费时长",
  });
});

for (const [entry, evidence] of [
  ["audio", { audioDurationMs: 1 }],
  ["batch", { audioDurationMs: 360000 }],
  ["audio", { resultUrl: "https://media.example.test/stored.wav" }],
]) {
  test(`Seed Audio ${entry} preserves ${evidence.audioDurationMs ?? "the result URL"} even without a request ID`, async () => {
    const project = projectFixture();
    project.agentGeneration = { entry, kind: "audio", modelId: "sound" };
    project.shots = [{ status: "reconciliation_required", stage: "audio", ...evidence }];
    const ui = await mountProject(project);
    nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
    const field = (type, input) => nodes(ui.render(), (node) => node.type === type && (!input || node.props.type === input))[0].props;
    const submit = () => field("form").onSubmit({ preventDefault() {} });
    assert.doesNotMatch(nodeText(ui.render()), /undefined|stored\.wav/);
    assert.deepEqual(field("Select").options.map(({ value }) => value), ["audio_result"]);
    const ms = field("input", "number");
    const url = evidence.resultUrl ? "" : "https://media.example.test/replacement.wav";
    assert.equal(field("input", "url").required, !evidence.resultUrl);
    assert.equal(ms.readOnly, Boolean(evidence.audioDurationMs));
    assert.equal(String(ms.value), String(evidence.audioDurationMs ?? ""));
    ms.onChange?.({ target: { value: "9900" } });
    field("input", "url").onChange({ target: { value: url } });
    field("textarea").onChange({ target: { value: "已核对供应商账单" } });
    field("Select").onChange("not_accepted");
    submit();
    await ui.settle();
    assert.equal(ui.calls.some(({ options }) => options), false);
    field("Select").onChange("audio_result");
    submit();
    await ui.settle();
    const body = JSON.parse(ui.calls.find(({ options }) => options).options.body);
    assert.equal(body.audioDurationMs, evidence.audioDurationMs ?? 9900);
    assert.equal(body.value, url);
  });
}

test("audio with no admission evidence still permits verified non-admission", async () => {
  const project = projectFixture();
  project.agentGeneration = { entry: "audio", kind: "audio", modelId: "sound" };
  project.shots = [{ status: "reconciliation_required", stage: "audio", audioDurationMs: 0 }];
  const ui = await mountProject(project);
  nodes(ui.render(), (node) => node.type === "button" && nodeText(node) === "核对")[0].props.onClick();
  const options = nodes(ui.render(), (node) => node.type === "Select")[0].props.options;
  assert.deepEqual(options.map(({ value }) => value), ["audio_result", "not_accepted"]);
  assert.equal(nodes(ui.render(), (node) => node.type === "input" && node.props.type === "number")[0].props.value, "");
});
