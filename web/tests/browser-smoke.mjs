// Built assets + real Chromium + disposable HTTPS session fixture.
// Optional real Go Console phase; only the Kubernetes upstream is replaced.
// No production credentials, external network, or physical GPU claim.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { X509Certificate, createHash } from "node:crypto";
import { once } from "node:events";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { createServer, request } from "node:https";
import { createServer as createPortProbe } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

const [chrome, goConsole] = process.argv.slice(2);
const goPassword = "ccp-consumer-test-only";
const goToken = "react-kubernetes-fixture";
let kubeDenied = false;
let kubeReads = 0;
assert.ok(chrome, "pass the Chromium executable");
const dist = resolve(dirname(fileURLToPath(import.meta.url)), "../dist");
const profile = await mkdtemp(join(tmpdir(), "ccp-react-browser-"));
const key = join(profile, "key.pem");
const cert = join(profile, "cert.pem");
const sleep = (ms) => new Promise((done) => setTimeout(done, ms));
const session = { authenticated: true, project_id: "fixture-project", csrf_token: "fixture-csrf" };
const cookie = "ccp_fixture=fixture-session";
let mode = "demo";
let authenticated = false;
let forbidden = false;
let duplicate = false;
let hold;
let logoutAccepted = false;
let child, ws, server, vite, go, goVite;
let origin;

function snapshot() {
  const at = Date.now();
  const common = {
    project_id: session.project_id,
    status: "AVAILABLE",
    source: mode === "demo" ? "synthetic/demo" : "kubernetes/core/v1/node.status",
    observed_at: new Date(at - 10_000).toISOString(),
    expires_at: new Date(at + 120_000).toISOString(),
  };
  const resource = { cluster_id: "fixture-cluster", name: "fixture-worker", resource_version: "42" };
  const items = [
    { ...common, resource: { ...resource, kind: "Node", uid: "node-uid" }, expires_at: new Date(at - 1000).toISOString() },
    { ...common, status: "UNKNOWN", resource: { ...resource, kind: "NodeGPUResource", node_uid: "node-uid" },
      reported_quantity: { resource_name: "nvidia.com/gpu", capacity: "0", allocatable: "1" } },
  ];
  if (duplicate) items.push(items[0]);
  return { data_mode: mode, generated_at: new Date(at).toISOString(), items };
}

function json(res, status, data, headers = {}) {
  res.writeHead(status, { "Content-Type": "application/json", "Cache-Control": "no-store", ...headers });
  res.end(JSON.stringify(data));
}

async function until(fn, label, timeout = 12_000) {
  const end = Date.now() + timeout;
  while (Date.now() < end) {
    if (await fn()) return;
    await sleep(50);
  }
  throw new Error("Browser condition not met: " + label);
}

try {
  execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
    "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", key, "-out", cert],
    { stdio: "ignore" });
  const certificate = await readFile(cert);
  const pin = createHash("sha256").update(new X509Certificate(certificate).publicKey.export({ type: "spki", format: "der" })).digest("base64");
  server = createServer({ key: await readFile(key), cert: certificate }, async (req, res) => {
    try {
      const path = new URL(req.url, origin).pathname;
      if (path.startsWith("/api/") && req.headers.host !== new URL(origin).host) return json(res, 421, {});
      if (goConsole && path === "/api/v1/nodes" && req.method === "GET") {
        kubeReads++;
        if (req.url !== "/api/v1/nodes?limit=100" || req.headers.authorization !== "Bearer " + goToken || kubeDenied) {
          return json(res, 403, { message: "PRIVATE_KUBE_FIXTURE" });
        }
        return json(res, 200, { metadata: { resourceVersion: "42" }, items: [{
          metadata: { name: "go-live-fixture-node", uid: "go-live-fixture-uid", resourceVersion: "42" },
          status: { conditions: [{ type: "Ready", status: "True" }],
            capacity: { "nvidia.com/gpu": "2" }, allocatable: { "nvidia.com/gpu": "0" } },
        }] });
      }
      const allowed = authenticated && req.headers.cookie === cookie;
      const sameOriginMutation = req.headers.origin === origin &&
        (req.headers["sec-fetch-site"] === undefined || req.headers["sec-fetch-site"] === "same-origin");
      if (path === "/api/v1/console/login" && req.method === "POST") {
        let body = "";
        for await (const chunk of req) body += chunk;
        const input = JSON.parse(body);
        if (!sameOriginMutation || input.username !== "fixture-admin" || input.password !== "fixture-password") {
          return json(res, 401, {});
        }
        authenticated = true;
        return json(res, 200, { authenticated: true }, { "Set-Cookie": cookie + "; HttpOnly; Secure; SameSite=Strict; Path=/" });
      }
      if (path === "/api/v1/console/session" && req.method === "GET") {
        if (hold) await hold;
        return allowed && authenticated ? json(res, 200, session) : json(res, 401, {});
      }
      if (path === "/api/v1/console/logout" && req.method === "POST") {
        if (!allowed || !sameOriginMutation || req.headers["x-ccp-csrf"] !== session.csrf_token) {
          return json(res, 403, {});
        }
        logoutAccepted = true;
        authenticated = false;
        res.writeHead(204, { "Set-Cookie": cookie + "; HttpOnly; Secure; SameSite=Strict; Path=/; Max-Age=0" });
        return res.end();
      }
      if (path === "/api/v1/observations" && req.method === "GET") {
        if (mode === "live" && !allowed) return json(res, 401, {});
        return forbidden ? json(res, 403, {}) : json(res, 200, snapshot());
      }
      const file = resolve(dist, "." + (path === "/" ? "/index.html" : path));
      if (!file.startsWith(dist + sep)) return json(res, 404, {});
      const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css" };
      const type = types[file.slice(file.lastIndexOf("."))];
      if (!type) return json(res, 404, {});
      const bytes = await readFile(file);
      res.writeHead(200, { "Content-Type": type, "Cache-Control": "no-store" });
      res.end(bytes);
    } catch {
      if (!res.headersSent) json(res, 404, {});
      else res.end();
    }
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  origin = "https://127.0.0.1:" + server.address().port;

  child = spawn(chrome, ["--headless=new", "--no-first-run", "--disable-background-networking",
    "--disable-component-update", "--disable-dev-shm-usage", "--remote-debugging-address=127.0.0.1",
    "--remote-debugging-port=0", "--user-data-dir=" + profile,
    "--ignore-certificate-errors-spki-list=" + pin, "about:blank"], { stdio: ["ignore", "ignore", "pipe"] });
  let stderr = "";
  child.stderr.on("data", (chunk) => { stderr = (stderr + chunk).slice(-4000); });
  let launchError;
  child.on("error", (error) => { launchError = error; });
  let endpoint;
  await until(async () => {
    if (launchError) throw launchError;
    assert.equal(child.exitCode, null, "Chromium exited: " + stderr);
    try {
      const port = Number((await readFile(join(profile, "DevToolsActivePort"), "utf8")).split("\n")[0]);
      const pages = await (await fetch("http://127.0.0.1:" + port + "/json/list")).json();
      endpoint = pages.find((page) => page.type === "page")?.webSocketDebuggerUrl;
      return endpoint && new URL(endpoint).hostname === "127.0.0.1";
    } catch { return false; }
  }, "Chromium ready", 25_000);
  ws = new WebSocket(endpoint);
  await once(ws, "open");
  let id = 0;
  const pending = new Map();
  const exceptions = [];
  ws.addEventListener("message", ({ data }) => {
    const result = JSON.parse(data);
    if (result.method === "Runtime.exceptionThrown") exceptions.push(result.method);
    const reply = pending.get(result.id);
    if (!reply) return;
    pending.delete(result.id);
    if (result.error) reply.reject(Error("CDP command failed"));
    else reply.resolve(result.result);
  });
  const send = (method, params = {}) => new Promise((resolve, reject) => {
    const requestID = ++id;
    pending.set(requestID, { resolve, reject });
    ws.send(JSON.stringify({ id: requestID, method, params }));
  });
  async function evaluate(expression) {
    const result = await send("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true });
    assert.ok(!result.exceptionDetails, "browser evaluation failed");
    return result.result.value;
  }
  const body = () => evaluate("document.body?.innerText || ''");
  const contains = (text) => until(async () => (await body()).includes(text), text);
  const absent = async (text) => assert.ok(!(await body()).includes(text), "unexpected " + text);
  const click = async (label) => assert.equal(await evaluate(`(() => {
    const button = [...document.querySelectorAll("button")].find(b => b.textContent.includes(${JSON.stringify(label)}));
    if (!button || button.disabled) return false;
    button.click(); return true;
  })()`), true, "click " + label);
  async function navigate(path, base = origin) {
    const result = await send("Page.navigate", { url: base + path });
    assert.equal(result.errorText, undefined);
  }

  await send("Runtime.enable");
  await send("Page.enable");
  await navigate("/");
  await contains("Demo 数据已加载");
  await click("Clusters");
  await contains("观察过期");
  await click("GPUs");
  await contains("CONFLICT");
  await contains("未验证");
  assert.equal(await evaluate("document.querySelector('tbody tr').cells[2].innerText"), "0");
  for (const width of [320, 390, 768, 1440]) {
    await send("Emulation.setDeviceMetricsOverride", { width, height: 800, deviceScaleFactor: 1, mobile: false });
    await until(() => evaluate(`innerWidth === ${width}`), "viewport " + width);
    assert.equal(await evaluate("document.documentElement.scrollWidth <= innerWidth"), true, "layout " + width);
  }

  mode = "live";
  await navigate("/live.html");
  await contains("管理员登录");
  await absent("fixture-worker");
  async function fillLogin(username = "fixture-admin", password = "fixture-password") {
    await evaluate(`(() => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set;
      for (const [input, value] of [[document.querySelector('input[autocomplete=username]'), ${JSON.stringify(username)}],
        [document.querySelector('input[type=password]'), ${JSON.stringify(password)}]]) {
        setter.call(input, value); input.dispatchEvent(new Event("input", { bubbles: true }));
      }
    })()`);
    await click("登录并读取授权资源");
  }
  await fillLogin();
  await contains("Live 会话与项目范围已验证");
  assert.equal(await evaluate("document.cookie.includes('ccp_fixture') || localStorage.length || sessionStorage.length"), 0);
  await click("Clusters");
  await contains("fixture-worker");
  let release;
  hold = new Promise((resolve) => { release = resolve; });
  forbidden = true;
  await click("刷新观察");
  await contains("正在验证数据源与观察快照");
  await absent("fixture-worker");
  await absent("fixture-project");
  release();
  hold = undefined;
  await contains("诊断代码：FORBIDDEN");
  await absent("fixture-project");
  forbidden = false;
  duplicate = true;
  await click("重新验证");
  await contains("诊断代码：OBSERVATION_CONFLICT");
  await absent("fixture-worker");
  duplicate = false;
  await click("重新验证");
  await contains("fixture-worker");

  await evaluate("window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }))");
  await absent("fixture-worker");
  authenticated = false;
  await evaluate("window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))");
  await contains("管理员登录");
  await absent("fixture-project");
  authenticated = true;
  await navigate("/live.html");
  await contains("Live 会话与项目范围已验证");
  await click("退出登录");
  await contains("管理员登录");
  await until(() => logoutAccepted, "CSRF-protected fixture logout");
  await absent("fixture-project");
  // Run the real Vite HTTPS development proxy, trusting only this fixture CA.
  const root = resolve(dist, "..");
  async function loopbackPort() {
    const portProbe = createPortProbe().listen(0, "127.0.0.1");
    await once(portProbe, "listening");
    const port = portProbe.address().port;
    await new Promise((done) => portProbe.close(done));
    return port;
  }
  async function proxyFor(target, track) {
    const listenPort = String(await loopbackPort());
    const processHandle = spawn(process.execPath, [join(root, "node_modules/vite/bin/vite.js"), "--host", "127.0.0.1", "--port", listenPort, "--strictPort"], {
      cwd: root,
      env: { ...process.env, CCP_CONSOLE_MODE: "live", CCP_API_TARGET: target,
        CCP_DEV_TLS_CERT: cert, CCP_DEV_TLS_KEY: key, NODE_EXTRA_CA_CERTS: cert, NO_COLOR: "1" },
      stdio: ["ignore", "pipe", "pipe"],
    });
    track(processHandle);
    let output = "";
    let proxyOrigin;
    let startError;
    processHandle.on("error", (error) => { startError = error; });
    for (const stream of [processHandle.stdout, processHandle.stderr]) {
      stream.on("data", (chunk) => { output = (output + chunk).slice(-4000); });
    }
    await until(() => {
      if (startError) throw startError;
      assert.equal(processHandle.exitCode, null, "Vite failed to start: " + output);
      proxyOrigin = output.match(/https:\/\/127\.0\.0\.1:\d+/)?.[0];
      return Boolean(proxyOrigin);
    }, "Vite HTTPS proxy", 15_000);
    return proxyOrigin;
  }
  const proxyOrigin = await proxyFor(origin, (value) => { vite = value; });
  // Valid fixture credentials cannot repair a hostile/missing Origin.
  for (const headers of [{ Origin: "https://example.invalid" }, {}, { Origin: origin },
    { Origin: proxyOrigin, "Sec-Fetch-Site": "same-site" }]) {
    const status = await new Promise((resolve, reject) => {
      const req = request(proxyOrigin + "/api/v1/console/login", {
        method: "POST", ca: certificate, headers: { ...headers, "Content-Type": "application/json" },
      }, (res) => { res.resume(); res.on("end", () => resolve(res.statusCode)); });
      req.on("error", reject);
      req.end(JSON.stringify({ username: "fixture-admin", password: "fixture-password" }));
    });
    assert.equal(status, 401);
    assert.equal(authenticated, false);
  }
  logoutAccepted = false;
  await navigate("/live.html", proxyOrigin);
  await contains("管理员登录");
  await fillLogin();
  await contains("Live 会话与项目范围已验证");
  await click("退出登录");
  await contains("管理员登录");
  await until(() => logoutAccepted, "proxied CSRF-protected logout");
  if (goConsole) {
    const tokenFile = join(profile, "go-kube.token"), verifier = join(profile, "go-admin.hash");
    await Promise.all([
      writeFile(tokenFile, goToken + "\n", { mode: 0o600 }),
      // Public test-only bcrypt hash. Not a deployment credential.
      writeFile(verifier, "$2b$10$w64uM29GvAguxtq4nQ0.MuJBL21L7TZtfweGLrB07cEnfC2.y1ag6\n", { mode: 0o600 }),
    ]);
    // Go requires an explicit valid port. Ask the OS instead of assuming a free port.
    const address = "127.0.0.1:" + await loopbackPort();
    go = spawn(resolve(goConsole), ["-addr", address, "-tls-cert", cert, "-tls-key", key,
      "-admin-user", "admin", "-admin-bcrypt-file", verifier, "-tenant", "tenant-fixture",
      "-project", "project-go-fixture", "-cluster", "cluster-go-fixture", "-kube-api", origin,
      "-kube-ca", cert, "-kube-token-file", tokenFile, "-gpu-resources", "nvidia.com/gpu"],
      { stdio: ["ignore", "ignore", "pipe"] });
    let goLog = "";
    let goError;
    go.on("error", (error) => { goError = error; });
    go.stderr.on("data", (chunk) => { goLog = (goLog + chunk).slice(-2000); });
    await until(() => {
      if (goError) throw goError;
      assert.equal(go.exitCode, null, "Go Console failed to start");
      return goLog.includes("console HTTPS listener bound");
    }, "Go HTTPS Console", 15_000);
    const live = await proxyFor("https://" + address, (value) => { goVite = value; });
    await navigate("/live.html", live);
    await contains("管理员登录");
    const status = () => evaluate("fetch('/api/v1/observations', {cache:'no-store'}).then(r => r.status)");
    assert.equal(await status(), 401);
    assert.equal(kubeReads, 0);
    await fillLogin("admin", goPassword);
    await contains("Live 会话与项目范围已验证");
    await contains("project-go-fixture");
    await click("Clusters");
    await contains("go-live-fixture-node");
    await click("GPUs");
    await contains("nvidia.com/gpu");
    kubeDenied = true;
    await click("刷新观察");
    await contains("当前数据不可用");
    await absent("nvidia.com/gpu");
    await absent("project-go-fixture");
    await absent("PRIVATE_KUBE_FIXTURE");
    kubeDenied = false;
    await click("重新验证");
    await contains("Live 会话与项目范围已验证");
    await click("退出登录");
    await contains("管理员登录");
    assert.equal(await status(), 401);
    assert.ok(kubeReads > 0);
    console.log("react_console_go_live=PASS anonymous=401 login=verified denied_upstream=403 withdrawal=verified recovery=verified logout=401 kubernetes=fixture physical_gpu=false production_package=false");
  }
  assert.deepEqual(exceptions, [], "uncaught browser exceptions");
  console.log("react_console_chromium=PASS backend=https-fixture dev_proxy=PASS physical_gpu=false production_package=false");
} finally {
  ws?.close();
  for (const handle of [goVite, go, vite]) {
    if (handle && handle.exitCode === null && handle.signalCode === null) {
      const closed = once(handle, "close");
      handle.kill("SIGTERM");
      await Promise.race([closed, sleep(3000)]);
      if (handle.exitCode === null && handle.signalCode === null) handle.kill("SIGKILL");
    }
  }
  if (child && child.exitCode === null && child.signalCode === null) {
    child.kill("SIGTERM");
    await Promise.race([once(child, "close"), sleep(3000)]);
  }
  server?.closeAllConnections();
  if (server) await new Promise((done) => server.close(done));
  await rm(profile, { recursive: true, force: true });
}
