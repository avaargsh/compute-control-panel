import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";
import { validateLocalAPITarget } from "./src/proxyTarget";

const root = fileURLToPath(new URL(".", import.meta.url));
const configuredMode = process.env.CCP_CONSOLE_MODE ?? "demo";
if (configuredMode !== "demo" && configuredMode !== "live") {
  throw new Error("CCP_CONSOLE_MODE must be demo or live");
}
const consoleMode = configuredMode;
const target = validateLocalAPITarget(
  consoleMode,
  process.env.CCP_API_TARGET ??
    (consoleMode === "live" ? "https://127.0.0.1:8443" : "http://127.0.0.1:8081"),
);

const tlsCert = process.env.CCP_DEV_TLS_CERT;
const tlsKey = process.env.CCP_DEV_TLS_KEY;
if (consoleMode === "live" && (!tlsCert || !tlsKey)) {
  throw new Error("Live Console development requires CCP_DEV_TLS_CERT and CCP_DEV_TLS_KEY");
}

export default defineConfig({
  root,
  plugins: [react()],
  server: {
    host: "127.0.0.1",
    https:
      consoleMode === "live"
        ? { cert: readFileSync(tlsCert!), key: readFileSync(tlsKey!) }
        : undefined,
    proxy: {
      "/api/v1": {
        target,
        changeOrigin: true,
        secure: true,
        configure(proxy) {
          proxy.on("proxyReq", (proxyRequest) => {
            // The API accepts only its configured HTTPS origin. The local
            // development proxy is the trusted same-origin browser boundary.
            if (consoleMode === "live") proxyRequest.setHeader("Origin", target);
          });
        },
      },
    },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    rollupOptions: {
      input: {
        demo: resolve(root, "index.html"),
        live: resolve(root, "live.html"),
      },
    },
  },
  test: {
    environment: "jsdom",
    setupFiles: ["./src/test/setup.ts"],
    clearMocks: true,
    restoreMocks: true,
  },
});
