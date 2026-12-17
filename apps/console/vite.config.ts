import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";
import { consoleAssetAccess, consoleObfuscation, resolveConsoleModulePreload } from "./build-access.mjs";

export default defineConfig({
  plugins: [react(), consoleObfuscation(), consoleAssetAccess()],
  base: "/console/",
  server: {
    port: 5177,
    proxy: {
      // 开发期直连本地 API（pnpm dev:api）；生产由 API 以 /console 路径托管构建产物。
      "/console/api": {
        target: process.env.VITE_API_PROXY?.trim() || "http://localhost:8787",
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: "dist",
    manifest: true,
    sourcemap: false,
    // 恢复同权/低权静态依赖预加载，消除多级懒加载串行瀑布流；权限边界仍由 consoleAssetAccess 硬校验。
    modulePreload: { resolveDependencies: resolveConsoleModulePreload },
    rolldownOptions: {
      output: {
        // 拆分稳定第三方框架与共用图标为独立 vendor/icons 分块（豁免混淆、长期缓存命中）。
        codeSplitting: {
          groups: [
            { name: "vendor", test: /node_modules[\\/](?:react|react-dom|scheduler)[\\/]/ },
            { name: "icons", test: /node_modules[\\/]lucide-react[\\/]/, minShareCount: 2 },
          ],
        },
        entryFileNames: "assets/[hash].js",
        chunkFileNames: "assets/[hash].js",
        assetFileNames: "assets/[hash][extname]",
      },
    },
  },
});
