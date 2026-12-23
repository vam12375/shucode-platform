import { readFile, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import JavaScriptObfuscator from "javascript-obfuscator";

function isThirdPartyChunk(chunk) {
  const ids = chunk?.moduleIds ?? Object.keys(chunk?.modules ?? {});
  if (ids.length === 0) return false;
  return ids.every((id) => {
    const normalized = id.replaceAll("\\", "/");
    return normalized.includes("/node_modules/") || normalized.startsWith("\0");
  });
}

export function consoleObfuscation() {
  return {
    name: "console-obfuscation",
    apply: "build",
    renderChunk(code, chunk) {
      // 纯第三方依赖（React/ReactDOM/lucide-react 等）不含业务机密，豁免混淆以消除热路径解析与查表开销。
      if (isThirdPartyChunk(chunk)) return null;
      // 仅增加静态分析成本，不使用 eval、反调试或自毁代码，兼容 CSP 与故障排查。
      return { code: JavaScriptObfuscator.obfuscate(code, {
        compact: true,
        seed: 7319,
        identifierNamesGenerator: "hexadecimal",
        renameGlobals: false,
        // 构建器稍后才替换资源哈希占位符，不能把模块 URL 编进字符串数组。
        reservedStrings: [".*\\.js.*", ".*\\.css.*"],
        stringArray: true,
        stringArrayEncoding: ["base64"],
        stringArrayThreshold: 0.75,
        stringArrayCallsTransform: false,
        controlFlowFlattening: false,
        deadCodeInjection: false,
        debugProtection: false,
        selfDefending: false,
        sourceMap: false,
        target: "browser-no-eval",
      }).getObfuscatedCode(), map: null };
    },
  };
}

// 恢复同权或更低权限静态依赖的 modulePreload：
// index.html 仅静态依赖 public 资源（由 consoleAssetAccess 校验），动态入口仅预加载自身同级/低级静态依赖，
// 消除多级懒加载串行瀑布流且不向低权限页面泄露高权限分块。
export function resolveConsoleModulePreload(_filename, deps) {
  return deps.filter((dep) => !dep.endsWith(".map"));
}

// 每个动态入口显式声明权限。先走完公开入口的静态依赖，再走会话和管理入口。
// 以前按动态导入出现顺序递归，工作台会抢先把公开邀请页共用的组件标成需登录。
const page = (name) => `src/pages/${name}.tsx`;
const entries = {
  public: ["index.html", page("Invite")],
  session: [
    "src/App.tsx", "src/components/MfaSettings.tsx",
    ...["Tenant", "ApiKeys", "Audit", "Devices", "ModelStatus", "Payments", "QuotaRequests", "Usage"].map(page),
  ],
  platform: [
    "src/RootConsole.tsx",
    ...[
      "ApiDocs", "ConfigPage", "CreditPackages", "MediaModels", "Portraits", "ModelDisplay", "Models", "Ops", "Org",
      "Overview", "PaymentConfig", "Pricing", "Providers", "Releases", "TeamDetail", "TemplateLibrary", "UiLibrary",
    ].map(page),
  ],
  setup: [page("RootSetup")],
};
const entryAccess = new Map(Object.entries(entries).flatMap(([level, keys]) => keys.map((key) => [key, level])));
const canLoad = (level, dependency) =>
  dependency === "public" || dependency === level || (dependency === "session" && level === "platform");

function sourceAccess(id) {
  // 非入口的页面子组件默认仅平台可读，只有公共登录页和团队图表由更低权限共用。
  const path = id.replaceAll("\\", "/");
  const key = path.slice(path.lastIndexOf("/src/") + 1);
  if (key === page("Login")) return "public";
  if (key === page("organization-charts")) return "session";
  return entryAccess.get(key) ?? (/^src\/pages\/.*\.tsx?$/.test(key) ? "platform" : undefined);
}

// 白名单来自实际构建依赖图，不能把“随机文件名”或前端菜单判断当作授权。
export function consoleAssetAccess() {
  return {
    name: "console-asset-access",
    apply: "build",
    async writeBundle(options, bundle) {
      const dir = resolve(options.dir);
      const manifest = JSON.parse(await readFile(resolve(dir, ".vite/manifest.json"), "utf8"));
      const files = {};
      const assign = (file, access) => {
        if (files[file]) {
          if (!canLoad(access, files[file])) throw new Error(`Incompatible console asset: ${file}`);
          return false;
        }
        files[file] = access;
        return true;
      };
      const visit = (key, access) => {
        const item = manifest[key];
        if (!item) throw new Error(`Missing console entry: ${key}`);
        if (!assign(item.file, access)) return;
        for (const file of [...(item.css ?? []), ...(item.assets ?? [])]) assign(file, access);
        for (const imported of item.imports ?? []) visit(imported, access);
      };
      for (const [key, access] of entryAccess) {
        visit(key, access);
        if (files[manifest[key].file] !== access) throw new Error(`Incorrect console entry access: ${key}`);
      }
      for (const [key, item] of Object.entries(manifest)) {
        if (!files[item.file] || (item.isDynamicEntry && !entryAccess.has(key))) {
          throw new Error(`Unclassified console asset: ${key}`);
        }
      }
      for (const chunk of Object.values(bundle)) {
        if (chunk.type !== "chunk") continue;
        const access = files[chunk.fileName];
        for (const id of Object.keys(chunk.modules)) {
          const required = sourceAccess(id);
          if (required && !canLoad(access, required)) {
            throw new Error(`Console module ${id} cannot be included in ${access} assets`);
          }
        }
      }
      files["favicon.png"] = "public";
      files["theme.js"] = "public";
      await writeFile(resolve(dir, "asset-access.json"), JSON.stringify({ version: 1, files }));
    },
  };
}
