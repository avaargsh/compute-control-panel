import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";
import { liveProxyOrigin, validateLocalAPITarget } from "./src/proxyTarget";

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
        // Keep the incoming Host intact until the browser Origin is checked.
        changeOrigin: consoleMode === "demo",
        secure: true,
        configure(proxy) {
          proxy.on("proxyReq", (proxyRequest, request) => {
            // Preserve the Go API's exact-origin mutation boundary. Never
            // translate a cross-site or missing Origin into an allowed one.
            if (consoleMode === "live") {
              if (request.method === "POST") {
                proxyRequest.setHeader("Origin", liveProxyOrigin(request.headers, target));
              }
              proxyRequest.setHeader("Host", new URL(target).host);
            }
          });
        },
      },
    },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    // Vite reports actual third-party modules present in the production chunks.
    // The root-level evidence file is not served or embedded by Go.
    license: { fileName: "third-party-licenses.json" },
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
