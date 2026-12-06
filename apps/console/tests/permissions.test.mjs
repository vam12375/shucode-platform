import assert from "node:assert/strict";
import test from "node:test";
import {
  isTeamManager,
  resolveConsoleSection,
  routeAllowed,
  scopedPath,
} from "../src/permissions.ts";

const user = {
  id: "u1",
  email: "member@example.test",
  displayName: "Member",
  role: "user",
};
const membership = {
  team: { id: "team-a" },
  role: "admin",
  memberDisabledAt: null,
};

test("team management follows active membership rather than global admin", () => {
  assert.equal(isTeamManager({ ...user, role: "admin" }), false);
  assert.equal(isTeamManager(user, membership), true);
  assert.equal(isTeamManager(user, { ...membership, role: "owner" }), true);
  assert.equal(isTeamManager(user, { ...membership, role: "member" }), false);
  assert.equal(
    isTeamManager(user, { ...membership, memberDisabledAt: "2026-10-18" }),
    false,
  );
  assert.equal(
    isTeamManager(user, {
      ...membership,
      team: { ...membership.team, disabledAt: "2026-10-18" },
    }),
    false,
  );
  assert.equal(isTeamManager({ ...user, platformAccess: true }), true);
});

test("direct navigation cannot expose platform management to team admins", () => {
  for (const section of [
    "overview",
    "credit-packages",
    "pricing",
    "models",
    "model-display",
    "providers",
    "ops",
    "users",
    "config",
    "releases",
    "ui",
    "teams",
  ]) {
    assert.equal(routeAllowed(section, false, true), false, section);
    assert.equal(routeAllowed(section, true, true), true, section);
  }
  for (const section of [
    "team",
    "members",
    "policy",
    "team-settings",
    "audit",
    "quota-requests",
  ]) {
    assert.equal(routeAllowed(section, false, false), false, section);
    assert.equal(routeAllowed(section, false, true), true, section);
  }
  for (const section of ["usage", "devices", "profile", "catalog", "invite", "payments", "model-status"])
    assert.equal(routeAllowed(section, false, false), true);
  assert.equal(routeAllowed("credit-packages", false, false), false);
  assert.equal(routeAllowed("credit-packages", false, true), false);
  assert.equal(routeAllowed("credit-packages", true, false), true);
});

test("scope covers usage, charts, CSV, audit and member lists without affecting authentication", () => {
  for (const path of [
    "/usage",
    "/usage/series",
    "/usage/export",
    "/audit",
    "/users",
    "/models",
    "/model-status",
    "/devices",
  ])
    assert.equal(scopedPath(path, "team-a"), `${path}?teamId=team-a`);
  // 模型状态与「可用模型」共用团队模型白名单；缺 teamId 时多团队成员会 409 或看到默认团队的目录。
  assert.equal(
    scopedPath("/model-status?window=24h", "team-a"),
    "/model-status?window=24h&teamId=team-a",
  );
  assert.equal(
    scopedPath("/usage?from=2026-10-01", "team a"),
    "/usage?from=2026-10-01&teamId=team+a",
  );
  assert.equal(
    scopedPath("/usage?teamId=team-b", "team-a"),
    "/usage?teamId=team-b",
  );
  assert.equal(scopedPath("/auth/me", "team-a"), "/auth/me");
  assert.equal(scopedPath("/model-display", "team-a"), "/model-display");
  assert.equal(
    scopedPath("/teams/team-a/policy", "team-a"),
    "/teams/team-a/policy",
  );
  assert.equal(scopedPath("/usage", ""), "/usage");
});

test("legacy teams entry routes members to personal usage and managers to the workspace", () => {
  assert.equal(resolveConsoleSection("teams", false, false), "usage");
  assert.equal(resolveConsoleSection("teams", false, true), "team");
  assert.equal(resolveConsoleSection("teams", true, true), "teams");
  assert.equal(resolveConsoleSection("invite", false, false), "invite");
});
