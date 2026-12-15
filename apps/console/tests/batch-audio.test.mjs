import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { runInNewContext } from "node:vm";
import * as credits from "@shucode-platform/contracts/credits";
import ts from "typescript";

const source = await readFile(new URL("../src/pages/BatchAudio.tsx", import.meta.url), "utf8");
const compiled = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2022 },
}).outputText;

test("root separately enables and disables the Ark audio catalog with exact unit prices and matching versions", async () => {
  const state = [], effects = [], calls = [], messages = [];
  const jsx = (type, props) => ({type, props});
  const output = {};
  let cursor;
  const modules = {
    react: {
      useCallback: (fn) => fn,
      useState(initial) {
        const i = cursor++;
        if (!(i in state)) state[i] = typeof initial === "function" ? initial() : initial;
        return [state[i], (value) => {state[i] = typeof value === "function" ? value(state[i]) : value;}];
      },
      useEffect(effect) {
        const i = cursor++;
        if (!(i in state)) {
          state[i] = true;
          effects.push(effect);
        }
      },
    },
    "react/jsx-runtime": { jsx, jsxs: jsx },
    "@shucode-platform/contracts/credits": credits,
    "../components/Feedback.js": { toastOk(message) { messages.push(message); } },
    "../components/Select.js": { Select: "Select" },
    "../components/StatusChip.js": { Chip: "Chip", Notice: "Notice" },
    "../api.js": {
      async apiWithResponse(path, options) {
        assert.equal(path, "/media/batch-audio");
        if (options?.method === "PUT") calls.push(options);
        return {data: options?.body ? JSON.parse(options.body) : undefined, response: {headers: new Headers({"X-Media-Catalog-Version": '"v' + calls.length + '"'})}};
      },
    },
  };
  runInNewContext(compiled, {exports:output, require: (name) => modules[name], AbortController});
  const render = () => {
    cursor = 0;
    const page = output.BatchAudio({providers:[
      {id:"ark",name:"Ark",enabled:true,baseUrl:"https://ark.example/api/v3"},
      {id:"other",name:"Other",enabled:true,baseUrl:"https://other.example/v1"},
    ]});
    effects.splice(0).forEach((effect) => effect());
    return page;
  };
  function nodes(node) {
    if (Array.isArray(node)) return node.flatMap(nodes);
    return node?.props ? [node, ...nodes(node.props.children)] : [];
  }
  const control = (name) => nodes(render()).find(node => node.props.name === name).props;
  function text(node) {
    if (Array.isArray(node)) return node.map(text).join("");
    return node?.props ? text(node.props.children) : node ?? "";
  }
  render();
  await new Promise(setImmediate);
  assert.equal(render().props["aria-label"], "Seed Audio 配置");
  assert.match(text(render()), /独立音频与批量成片共用/);
  assert.match(text(render()), /\/api\/v1\/media\/audio/);
  const select = nodes(render()).find(node => node.type === "Select").props;
  assert.deepEqual(Array.from(select.options, (option) => option.value), ["", "ark"]);
  select.onChange("ark");
  for (const [name,value] of Object.entries({id:"audio",name:"Test",upstreamModel:"doubao-seed-audio-1-5-261128",priceVersion:"v1",price:"1.5",cost:"1"})) {
    control(name).onChange({target:{value}});
  }
  nodes(render()).find(node => node.type === "form").props.onSubmit({preventDefault(){}});
  await new Promise(setImmediate);
  assert.equal(calls[0].headers["If-Match"], '"v0"');
  assert.deepEqual(JSON.parse(calls[0].body),{id:"audio",name:"Test",providerId:"ark",upstreamModel:"doubao-seed-audio-1-5-261128",priceVersion:"v1",priceMicroPerSecond:2500000,costMicroPerSecond:1666667});
  assert.match(messages[0], /Seed Audio/);
  assert.match(text(render()), /credit \/ 分钟/);
  assert.match(text(render()), /9(?:\.0+)? credit/);
  assert.equal(Number(control("price").value),1.5);
  assert.equal(Number(control("cost").value),1.0000002);
  for (const [name,value] of Object.entries({price:"0.00000060",cost:"0"})) control(name).onChange({target:{value}});
  const save = () => nodes(render()).find(node => node.type === "form").props.onSubmit({preventDefault(){}});
  save();
  await new Promise(setImmediate);
  assert.equal(JSON.parse(calls[1].body).priceMicroPerSecond,1);
  control("price").onChange({target:{value:"0.00000001"}});
  save();
  await new Promise(setImmediate);
  assert.equal(calls.length,2);
  control("disable").onClick();
  const warning = nodes(render()).find(node => node.type === "Notice" && node.props.tone === "stop");
  assert.match(text(warning), /独立音频与批量成片/);
  assert.match(text(warning), /已受理的任务继续按原价结算/);
  control("confirm-disable").onClick();
  await new Promise(setImmediate);
  assert.equal(calls[2].headers["If-Match"], '"v2"');
  assert.equal(calls[2].body,"null");
  assert.match(messages[2], /独立音频与批量成片/);
});
