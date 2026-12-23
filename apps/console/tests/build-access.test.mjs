import assert from "node:assert/strict";
import { mkdtemp, readFile, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { build } from "vite";
import { consoleAssetAccess } from "../build-access.mjs";

test("production assets enforce public, session, platform and setup boundaries", async () => {
  const outDir = await mkdtemp(join(tmpdir(), "console-access-"));
  try {
    const root = fileURLToPath(new URL("..", import.meta.url));
    const output = await build({ root, configFile: join(root, "vite.config.ts"), logLevel: "silent", build: { outDir } });
    const policy = JSON.parse(await readFile(join(outDir, "asset-access.json"), "utf8"));
    const manifest = JSON.parse(await readFile(join(outDir, ".vite/manifest.json"), "utf8"));
    assert.equal(policy.version, 1);
    const expected = {
      "index.html": "public",
      "src/pages/Invite.tsx": "public",
      "src/pages/RootSetup.tsx": "setup",
      "src/App.tsx": "session",
      "src/components/MfaSettings.tsx": "session",
      "src/pages/Tenant.tsx": "session",
      "src/pages/ModelStatus.tsx": "session",
      "src/pages/Usage.tsx": "session",
      "src/pages/Payments.tsx": "session",
      "src/RootConsole.tsx": "platform",
      "src/pages/PaymentConfig.tsx": "platform",
      "src/pages/Overview.tsx": "platform",
      "src/pages/ApiDocs.tsx": "platform",
      "src/pages/MediaModels.tsx": "platform",
      "src/pages/Portraits.tsx": "platform",
      "src/pages/TemplateLibrary.tsx": "platform",
    };
    for (const [entry, level] of Object.entries(expected)) {
      assert.equal(policy.files[manifest[entry].file], level, entry);
      if (entry !== "index.html") assert.ok(manifest[entry].isDynamicEntry, entry);
    }

    // 浏览器会按静态依赖继续加载 JS 和样式，公开邀请、初始化页不能依赖登录分块。
    const visible = {
      public: ["public"],
      setup: ["public", "setup"],
      session: ["public", "session"],
      platform: ["public", "session", "platform"],
    };
    for (const [key, item] of Object.entries(manifest)) {
      const access = policy.files[item.file];
      const deps = (item.imports ?? []).map((dep) => manifest[dep].file);
      for (const file of [...deps, ...(item.css ?? []), ...(item.assets ?? [])]) {
        assert.ok(visible[access].includes(policy.files[file]), `${key} cannot load ${file}`);
      }
    }
    // 总览首屏不应执行其他路由（尤其是接口文档的索引构建）。
    const initial = new Set();
    const visit = (key) => {
      if (initial.has(key)) return;
      initial.add(key);
      for (const dep of manifest[key].imports ?? []) visit(dep);
    };
    for (const key of ["index.html", "src/App.tsx", "src/RootConsole.tsx", "src/pages/Overview.tsx"]) visit(key);
    assert.deepEqual([...initial].filter((key) => key.startsWith("src/pages/")), ["src/pages/Overview.tsx"]);
    const initialFiles = new Set([...initial].map((key) => manifest[key].file));
    for (const chunk of output.output.filter((item) => item.type === "chunk")) {
      if (initialFiles.has(chunk.fileName)) {
        assert.doesNotMatch(Object.keys(chunk.modules).join("\n"), /\/src\/pages\/(?:apiDocumentation|ApiDocs|MediaModels|TemplateLibrary)\./);
      }
      assert.ok(policy.files[chunk.fileName], chunk.fileName);
      assert.doesNotMatch(chunk.code, /!~\{|sourceMappingURL|VITE_APP_SUBJECT|BOOTSTRAP_SECRET/);
      if (["public", "session"].includes(policy.files[chunk.fileName])) {
        assert.doesNotMatch(chunk.code, /toapis|toapis\.com|ROOT SETUP|role\s*[:=]+\s*["'`]root/i);
      }
      if (policy.files[chunk.fileName] === "public") {
        for (const name of ["RootSetupPage", "rootInitialized", "BOOTSTRAP_SECRET"]) {
          assert.ok(!chunk.code.includes(name) && !chunk.code.includes(Buffer.from(name).toString("base64")), `private role symbol shipped publicly: ${name}`);
        }
      }
    }
    assert.ok((await readdir(join(outDir, "assets"))).every((name) => !name.endsWith(".map")));
    const html = await readFile(join(outDir, "index.html"), "utf8");
    assert.equal(policy.files["theme.js"], "public");
    assert.match(html, /<script src="\/console\/theme\.js"\s*><\/script>/);
    assert.ok(html.indexOf("/console/theme.js") < html.indexOf("<body>"));
    assert.doesNotMatch(html, /<script(?![^>]*\bsrc=)[^>]*>/);
    assert.match(await readFile(join(outDir, "theme.js"), "utf8"), /console-theme/);
    for (const [file, level] of Object.entries(policy.files)) {
      if (level !== "public") assert.ok(!html.includes(file), `private asset preloaded: ${file}`);
    }
    // 校验第二阶段构建优化：纯第三方 vendor chunk 已拆出且豁免混淆；index.html 恢复同权 modulepreload；工作台 CSS 不进入 public。
    const vendorChunks = output.output.filter(
      (item) => item.type === "chunk" && item.moduleIds.length > 0 && item.moduleIds.every((id) => id.includes("/node_modules/") || id.startsWith("\0")),
    );
    assert.ok(vendorChunks.length >= 1, "expected at least one isolated third-party vendor chunk");
    for (const chunk of vendorChunks) {
      assert.doesNotMatch(chunk.code, /_0x[0-9a-f]{4,}/, `third-party chunk should skip obfuscation: ${chunk.fileName}`);
    }
    assert.match(html, /rel="modulepreload"/, "expected public static modulepreload links restored in index.html");
    const appCss = manifest["src/App.tsx"].css ?? [];
    assert.ok(appCss.length > 0 && appCss.every((file) => policy.files[file] === "session"), "workbench CSS should be session-scoped");
    // 在同一个临时产物上模拟误引入，验证权限边界冲突和漏分类都会中止构建。
    const classify = async (graph) => {
      await writeFile(join(outDir, ".vite/manifest.json"), JSON.stringify(graph));
      await consoleAssetAccess().writeBundle({ dir: outDir }, output.output);
    };
    await assert.rejects(classify({
      ...manifest, "src/pages/Unlisted.tsx": { file: "assets/unlisted.js", isDynamicEntry: true },
    }), /Unclassified console asset/);
    const leaked = structuredClone(manifest);
    leaked["src/pages/Payments.tsx"].imports.push("src/pages/PaymentConfig.tsx");
    await assert.rejects(classify(leaked), /Incorrect console entry access/);
  } finally { await rm(outDir, { recursive: true, force: true }); }
});
