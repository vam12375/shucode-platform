import assert from "node:assert/strict";
import { getEventListeners } from "node:events";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { runInNewContext } from "node:vm";
import ts from "typescript";
import * as permissions from "../src/permissions.ts";

const source = await readFile(new URL("../src/api.ts", import.meta.url), "utf8");
const compiled = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText;

// 只替换传输层，让调用经过实际的团队范围、共享逻辑和响应解包。
function client() {
  const calls = [], exports = {}, window = new EventTarget();
  runInNewContext(compiled, {
    exports, window, AbortController, Event, Error,
    require(name) {
      assert.equal(name, "./permissions.js");
      return permissions;
    },
    fetch(url, init) {
      const { promise, resolve, reject } = Promise.withResolvers();
      init.signal?.addEventListener("abort", () => reject(init.signal.reason), { once: true });
      calls.push({ url, init, respond(data, status = 200) {
        resolve(Response.json({ code: status === 200 ? 0 : status, data }, { status }));
      } });
      return promise;
    },
  });
  return { ...exports, calls, window };
}

test("sharedGet shares only identical scoped GETs in flight and removes listeners on success", async () => {
  const { calls, setApiTeamScope, sharedGet, api } = client();
  setApiTeamScope("team-a");
  const { signal } = new AbortController();
  const reads = [sharedGet("/devices", { signal }), sharedGet("/devices?teamId=team-a"),
    sharedGet("/devices?teamId="), sharedGet("/devices?userId=u"), api("/devices")];
  assert.deepEqual(calls.map(call => call.url), [
    "/console/api/devices?teamId=team-a", "/console/api/devices?teamId=",
    "/console/api/devices?userId=u&teamId=team-a", "/console/api/devices?teamId=team-a",
  ]);
  assert.ok(calls.every(({ init }) => init.credentials === "include"));
  calls.forEach((call, index) => call.respond(index));
  assert.deepEqual(await Promise.all(reads), [0, 0, 1, 2, 3]);
  assert.equal(getEventListeners(signal, "abort").length, 0);
  const next = sharedGet("/devices");
  assert.equal(calls.length, 5);
  calls[4].respond(4);
  assert.equal(await next, 4);
});

test("sharedGet detaches just the cancelled reader, including alongside a reader without a signal", async () => {
  for (const options of [{ signal: new AbortController().signal }, {}]) {
    const { calls, sharedGet } = client();
    const rail = new AbortController();
    const first = sharedGet("/teams", { signal: rail.signal });
    const second = sharedGet("/teams", options);
    rail.abort();
    await assert.rejects(first, { name: "AbortError" });
    assert.equal(calls[0].init.signal.aborted, false);
    const third = sharedGet("/teams");
    assert.equal(calls.length, 1);
    calls[0].respond("current");
    assert.deepEqual(await Promise.all([second, third]), ["current", "current"]);
  }
});

test("sharedGet skips pre-cancelled reads and aborts the transport only when all readers leave", async () => {
  const { calls, sharedGet } = client();
  await assert.rejects(sharedGet("/devices", { signal: AbortSignal.abort() }), { name: "AbortError" });
  assert.equal(calls.length, 0);
  const a = new AbortController(), b = new AbortController();
  const cancelled = [a, b].map(({ signal }) => assert.rejects(sharedGet("/devices", { signal }), { name: "AbortError" }));
  a.abort();
  assert.equal(calls[0].init.signal.aborted, false);
  b.abort();
  assert.equal(calls[0].init.signal.aborted, true);
  const next = sharedGet("/devices");
  await Promise.all(cancelled);
  await new Promise(setImmediate);
  const follower = sharedGet("/devices");
  assert.equal(calls.length, 2, "cleanup of a cancelled call must not evict its replacement");
  calls[1].respond("new");
  assert.deepEqual(await Promise.all([next, follower]), ["new", "new"]);
});

test("sharedGet drops failed requests and retries with a fresh transport", async () => {
  const { calls, sharedGet } = client();
  const { signal } = new AbortController();
  const reads = [sharedGet("/teams", { signal }), sharedGet("/teams")];
  assert.equal(calls.length, 1);
  calls[0].respond(null, 503);
  await Promise.all(reads.map(read => assert.rejects(read, { code: 503 })));
  assert.equal(getEventListeners(signal, "abort").length, 0);
  const retry = sharedGet("/teams", { signal });
  calls[1].respond("ok");
  assert.equal(await retry, "ok");
});

test("sharedGet isolates new sessions, team changes, writes and expired sessions even for the same URL", async () => {
  const { calls, setApiTeamScope, sharedGet, api, window } = client();
  let expirations = 0;
  window.addEventListener("console-session-expired", () => expirations++);
  setApiTeamScope("a");
  const old = sharedGet("/teams");
  setApiTeamScope("a");
  const reauthenticated = sharedGet("/teams");
  setApiTeamScope("b");
  const current = sharedGet("/teams");
  assert.equal(calls.length, 3);
  calls[0].respond(0);
  calls[1].respond(1);
  await Promise.all([old, reauthenticated]);
  const follower = sharedGet("/teams");
  assert.equal(calls.length, 3);
  const write = api("/teams", { method: "POST" });
  calls[3].respond("saved");
  await write;
  const refreshed = sharedGet("/teams");
  assert.equal(calls.length, 5);
  const expired = sharedGet("/devices");
  calls[5].respond(null, 401);
  await assert.rejects(expired, { code: 401 });
  assert.equal(expirations, 1);
  const last = sharedGet("/teams");
  assert.equal(calls.length, 7);
  for (const index of [6, 4, 2]) calls[index].respond(index);
  assert.deepEqual(await Promise.all([current, follower, refreshed, last]), [2, 2, 4, 6]);
});
