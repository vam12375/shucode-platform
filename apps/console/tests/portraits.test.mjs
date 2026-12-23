import test from "node:test";
import assert from "node:assert/strict";
import { routeAllowed } from "../src/permissions.ts";
import { connectionPayload, grantError, toggleId } from "../src/portraits.ts";

const state = { version: "1", project: "demo", providerId: "direct", grants: [{ teamId: "red", groupIds: ["cast"], modelIds: ["v"] }] };
test("only root can open private portrait management", () => {
  assert.equal(routeAllowed("portraits", false, true), false);
  assert.equal(routeAllowed("portraits", true, false), true);
});
test("a different source or account never inherits the previous cast", () => {
  const source = { project: "demo", providerId: "direct", accessKey: "", secretKey: "" };
  assert.deepEqual(connectionPayload(state, source).grants, state.grants);
  for (const diff of [{ project: "next" }, { providerId: "new" }, { accessKey: "mock", secretKey: "pair" }]) {
    assert.deepEqual(connectionPayload(state, { ...source, ...diff }).grants, []);
  }
});
test("each grant requires a unique team, explicit groups and models", () => {
  const [g] = state.grants;
  assert.equal(grantError([]), "");
  assert.equal(grantError([g]), "");
  assert.ok(grantError([g, g]));
  assert.ok(grantError([{ ...g, groupIds: toggleId(g.groupIds, "cast") }]));
  assert.ok(grantError([{ ...g, modelIds: [] }]));
  assert.deepEqual(g.groupIds, ["cast"]);
});
