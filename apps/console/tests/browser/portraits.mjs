import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";

// 向本地 Vite 提供完全隔离的控制台与目录响应，禁止访问外部服务。
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_CORE || "playwright-core");
const origin = "http://127.0.0.1:" + (process.env.PORTRAIT_TEST_PORT || "15391");
const output = process.env.PORTRAIT_TEST_OUTPUT;
if (output) await mkdir(output, { recursive: true });
const browser = await chromium.launch({ channel: "chrome" });
try {
  for (const width of [1366, 390]) {
    const page = await browser.newPage({ viewport: { width, height: 890 }, locale: "zh-CN" });
    if (width === 390) await page.addInitScript(() => localStorage.setItem("console-theme", "dark"));
    page.setDefaultTimeout(5500);
    const errors = [];
    page.on("pageerror", (err) => errors.push(err.message));
    const teams = [{ id: "red", name: "创意团队" }, { id: "blue", name: "运营团队" }];
    const groups = [{ id: "cast", name: "夏季短片" }, { id: "film", name: "品牌故事" }];
    const portraits = [
      { name: "苏夏 · 正面", groupId: "cast", group: groups[0].name, status: "Active", preview: "https://fixture.volces.com/image" },
      { name: "苏夏 · 侧面", groupId: "cast", group: groups[0].name, status: "Processing" },
      { name: "阿树", groupId: "film", group: groups[1].name, status: "Failed" },
    ];
    const state = {
      configured: false, version: "v1", project: "", providerId: "", canSave: true, grants: [], groups: [], teams,
      providers: [{ id: "ark", name: "方舟北京" }], models: [{ id: "v", providerId: "ark", name: "Seedance 2.0" }],
      syncError: "", lastSuccess: "", active: 0, total: 0,
    };
    let broken = false, conflict = false, prematureRead = false;
    await page.route("**/*", async (route) => {
      const req = route.request();
      const url = new URL(req.url());
      const path = url.pathname.replace(/^\/console\/api/, "");
      const method = req.method();
      const reply = (data, status = 200, msg = "") => route.fulfill({ status, json: { code: status === 200 ? 0 : status, msg, data } });
      if (url.hostname === "fixture.volces.com") return route.fulfill({ contentType: "image/svg+xml", body: '<svg xmlns="http://www.w3.org/2000/svg" width="180" height="220"><rect width="180" height="220" fill="#5e8896"/><circle cx="90" cy="85" r="34" fill="#c3dbe2"/><circle cx="90" cy="213" r="75" fill="#c3dbe2"/></svg>' });
      if (url.origin !== origin) return route.abort();
      if (!url.pathname.startsWith("/console/api/")) return route.continue();
      if (path === "/auth/me") return reply({ user: { id: "root", platformAccess: true, displayName: "系统管理员", email: "mock@example.test" } });
      if (path === "/teams") return reply({ teams });
      if (path === "/ops/alerts") return reply({ alerts: [] });
      if (path === "/media/portraits/test") return reply({ groups: 2, active: 1, total: 3 });
      if (path === "/media/portraits/sync") {
        if (broken) { state.syncError = "无法读取方舟目录"; return reply(null, 503, state.syncError); }
        Object.assign(state, { lastSuccess: "2026-12-22T02:32:06Z", groups, active: 1, total: 3, syncError: "" });
        return reply({});
      }
      if (path === "/media/portraits") {
        if (method === "GET") return reply(state);
        const payload = req.postDataJSON();
        if (conflict || payload.version !== state.version) return reply(null, 409, "版本冲突");
        if (method === "DELETE") Object.assign(state, { configured: false, project: "", providerId: "", grants: [] });
        else Object.assign(state, { configured: true, project: payload.project, providerId: payload.providerId, grants: payload.grants });
        state.version += "x";
        return reply({ saved: true });
      }
      if (path === "/media/portraits/catalog") {
        if (!state.lastSuccess) prematureRead = true;
        const filter = url.searchParams;
        const items = portraits.filter((p) => (!filter.get("status") || filter.get("status") === p.status) && (!filter.get("groupId") || p.groupId === filter.get("groupId")) && p.name.includes(filter.get("q") || ""));
        return reply({ items, page: 1, pageSize: 24, total: items.length });
      }
      if (path === "/media/portraits/usage") return reply({ items: [{ id: "abc-123", key: "k", entry: "batch", name: "苏夏", teamId: "red", group: "夏季短片", modelId: "v", createdAt: state.lastSuccess, status: "queued" }], total: 1, page: 1, pageSize: 24 });
      return reply(null, 503, "mock");
    });
    const button = (name) => page.getByRole("button", { name, exact: true });
    const click = (name) => button(name).click();
    const select = async (name, value) => {
      await click(name);
      await page.getByRole("option", { name: value, exact: true }).click();
    };
    const snap = async (name) => {
      const panel = page.locator(".portraits");
      await panel.waitFor();
      const { x, width: w } = await panel.boundingBox();
      assert.ok(x >= -1 && x + w <= width + 1 && await panel.evaluate((el) => el.scrollWidth <= el.clientWidth + 1), "overflow " + name + " " + width);
      if (output) await page.screenshot({ path: join(output, name + width + ".png"), animations: "disabled" });
    };
    try {
      await page.goto(origin + "/console/#/portraits");
      await button("测试连接").waitFor();
      await snap("initial");
      await page.getByLabel("Access Key ID").fill("synthetic-a");
      assert.ok(await button("测试连接").isDisabled());
      await page.getByLabel("Secret Access Key").fill("synthetic-b");
      await click("测试连接");
      await page.getByText(/连接成功，读取到 2/).waitFor();
      assert.equal(state.configured, false);
      await click("保存并同步");
      await page.getByText("阿树").waitFor();
      await page.getByAltText("苏夏 · 正面").waitFor();
      await snap("catalog");
      assert.equal(prematureRead, false);
      await select("素材状态", "处理中");
      await page.getByText("共 1 张").waitFor();
      await page.getByLabel("搜索", { exact: true }).fill("不存在");
      await page.getByText("没有符合条件的记录。").waitFor();
      await click("团队授权");
      for (const [i, team] of teams.entries()) {
        await select("选择团队", team.name);
        await click("添加团队");
        assert.ok(await button("保存授权").isDisabled());
        const card = page.locator(".portrait-grant").nth(i);
        await card.getByText(groups[i].name).click();
        await card.getByText("Seedance 2.0").click();
      }
      await snap("grants");
      await click("立即同步");
      await button("立即同步").waitFor();
      assert.equal(await page.locator(".portrait-grant input:checked").count(), 4);
      await click("保存授权");
      await page.getByText("团队授权已更新").waitFor();
      assert.deepEqual(state.grants.map((g) => g.groupIds), [["cast"], ["film"]]);
      await click("使用记录");
      await page.getByText("abc-123").waitFor();
      await snap("usage");
      await click("人像目录");
      broken = true;
      await click("立即同步");
      await page.getByText(/目录暂不可用/).waitFor();
      assert.equal(await page.locator(".portrait-item").count(), 0);
      broken = false;
      await click("立即同步");
      await page.getByText("阿树").waitFor();
      await click("团队授权");
      await button("移除团队").first().click();
      conflict = true;
      await click("保存授权");
      await button("重新加载").waitFor();
      conflict = false;
      await click("重新加载");
      await page.locator(".portrait-grant").nth(1).waitFor();
      await click("方舟连接");
      assert.equal(await page.getByLabel("Access Key ID").inputValue(), "");
      await click("断开连接");
      await page.getByRole("dialog").getByRole("button", { name: "断开连接" }).click();
      await page.getByText("未配置", { exact: true }).waitFor();
      assert.equal(state.configured, false);
      assert.deepEqual(errors, []);
      console.log("Portraits browser checks passed at width", width);
    } catch (err) {
      console.error(errors, (await page.locator("body").innerText()).slice(-750));
      throw err;
    } finally { await page.close(); }
  }
} finally { await browser.close(); }
