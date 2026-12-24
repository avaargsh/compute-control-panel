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
import { launchChromium, sleep, until } from "./chromium.mjs";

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
const session = { authenticated: true, project_id: "fixture-project", csrf_token: "fixture-csrf" };
const cookie = "ccp_fixture=fixture-session";
let mode = "demo";
let authenticated = false;
let forbidden = false;
let duplicate = false;
let extraDemoNodes = 0;
let hold;
let logoutAccepted = false;
let browser, server, vite, go, goVite;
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
  if (mode === "demo") {
    for (let i = extraDemoNodes; i >= 1; i--) {
      const name = "paging-node-" + String(i).padStart(2, "0");
      items.push({ ...common, resource: { ...resource, kind: "Node", name, uid: "uid-" + name } });
    }
  }
  if (duplicate) items.push(items[0]);
  return { data_mode: mode, generated_at: new Date(at).toISOString(), items };
}

function json(res, status, data, headers = {}) {
  res.writeHead(status, { "Content-Type": "application/json", "Cache-Control": "no-store", ...headers });
  res.end(JSON.stringify(data));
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

  browser = await launchChromium(chrome, pin);
  const { send, evaluate, contains, absent, click, exceptions } = browser;
  const navigate = (path, base = origin) => browser.navigate(base + path);
  await navigate("/");
  await contains("Demo 数据已加载");
  // Dashboard shortcuts use the existing authorized lists, not new API calls.
  for (const [label, heading] of [["查看集群", "集群与节点"], ["查看节点", "集群与节点"], ["查看 GPU 资源上报", "GPU 资源上报"]]) {
    await click(label);
    await until(() => evaluate(`document.querySelector("main h1")?.textContent === ${JSON.stringify(heading)}`), label);
    await contains("fixture-worker");
    if (label === "查看 GPU 资源上报") {
      await contains("Node.status 资源上报，不是设备清单");
      assert.equal(await evaluate("document.querySelector('tbody tr').cells[2].innerText"), "0");
    }
    await click("Dashboard");
    await contains("查看节点");
  }
  await send("Emulation.setDeviceMetricsOverride", { width: 320, height: 800, deviceScaleFactor: 1, mobile: false });
  await until(() => evaluate("innerWidth === 320"), "Dashboard narrow viewport");
  assert.equal(await evaluate("document.documentElement.scrollWidth <= innerWidth"), true, "Dashboard 320px layout");
  await send("Emulation.setDeviceMetricsOverride", { width: 1440, height: 800, deviceScaleFactor: 1, mobile: false });
  await click("Workloads");
  await contains("DEMO_UNSUPPORTED");
  await contains("未读取 Workload 列表，不代表零条记录");
  assert.equal(await evaluate("[...document.querySelectorAll('.workload-actions button')].length === 2 && [...document.querySelectorAll('.workload-actions button')].every(b => b.disabled)"), true);
  assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname.startsWith('/api/v1/workloads'))"), false);
  await click("Clusters");
  await until(() => evaluate("document.querySelector('tbody .badge-stale')?.title === '观察过期' && document.querySelector('tbody .badge-stale')?.innerText.includes('观察过期')"), "actual stale Node badge");
  const filterStatus = value => evaluate(`(() => { const select = document.querySelector('.resource-list-controls select'); select.value = ${JSON.stringify(value)}; select.dispatchEvent(new Event('change', { bubbles: true })); })()`);
  await filterStatus("AVAILABLE");
  await contains("没有匹配的资源，请调整搜索或筛选条件。");
  await absent("fixture-worker");
  await filterStatus("STALE");
  await contains("fixture-worker");
  const filterCluster = value => evaluate(`(() => { const select = document.querySelectorAll('.resource-list-controls select')[2]; select.value = ${JSON.stringify(value)}; select.dispatchEvent(new Event('change', { bubbles: true })); })()`);
  await filterCluster("fixture-cluster");
  await contains("匹配 1 / 共 1 条记录");
  const searchResources = value => evaluate(`(() => { const input = document.querySelector('.resource-list-controls input'); const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set; setter.call(input, ${JSON.stringify(value)}); input.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  await searchResources("no-such-node");
  await contains("没有匹配的资源，请调整搜索或筛选条件。");
  await absent("fixture-worker");
  await click("重置筛选");
  await contains("fixture-worker");
  await searchResources("  FIXTURE-WORKER  ");
  await contains("匹配 1 / 共 1 条记录");
  await searchResources("NODE-UID");
  await contains("匹配 1 / 共 1 条记录");
  await click("重置筛选");
  await evaluate("document.querySelector('tbody .node-evidence summary').click()");
  await contains("来源：synthetic/demo");
  await contains("主机与物理设备身份：未取得独立证据");
  await searchResources("no-such-node");
  await until(() => evaluate("document.querySelector('tbody .node-evidence') === null"), "filtered Node evidence withdrawn");
  await click("清除搜索");
  await contains("fixture-worker");
  assert.equal(await evaluate("document.querySelector('tbody .node-evidence').open"), false);
  await click("GPUs");
  await filterStatus("AVAILABLE");
  await contains("没有匹配的资源，请调整搜索或筛选条件。");
  assert.equal(await evaluate("document.querySelectorAll('tbody tr').length"), 0, "filtered GPU rows absent while authorized facet options remain");
  await filterStatus("all");
  await searchResources("no-such-gpu");
  await contains("没有匹配的资源，请调整搜索或筛选条件。");
  assert.equal(await evaluate("document.querySelectorAll('tbody tr').length"), 0, "filtered GPU rows absent while authorized facet options remain");
  await searchResources("NVIDIA.COM/GPU");
  await contains("nvidia.com/gpu");
  await contains("CONFLICT");
  await contains("未验证");
  assert.equal(await evaluate("document.querySelector('tbody tr').cells[2].innerText"), "0");
  await evaluate("document.querySelector('tbody details summary').click()");
  assert.equal(await evaluate("document.querySelector('tbody details').open"), true);
  await contains("来源：synthetic/demo");
  await contains("设备身份、型号、驱动、显存：未取得设备级证据");
  await evaluate("document.querySelector('tbody details summary').click()");
  assert.equal(await evaluate("document.querySelector('tbody details').open"), false);
  for (const width of [320, 390, 768, 1440]) {
    await send("Emulation.setDeviceMetricsOverride", { width, height: 800, deviceScaleFactor: 1, mobile: false });
    await until(() => evaluate(`innerWidth === ${width}`), "viewport " + width);
    assert.equal(await evaluate("document.documentElement.scrollWidth <= innerWidth"), true, "layout " + width);
  }

  extraDemoNodes = 26;
  await click("Clusters");
  await click("重置筛选");
  await click("刷新观察");
  await contains("匹配 27 / 共 27 条记录");
  await evaluate(`(() => { const select = document.querySelector('.resource-list-controls select[name="pageSize"]'); select.value = "10"; select.dispatchEvent(new Event("change", { bubbles: true })); })()`);
  await contains("第 1 / 3 页");
  const pageNames = () => evaluate("[...document.querySelectorAll('tbody tr td:first-child strong')].map(node => node.innerText)");
  const expectedPageNames = ["fixture-worker", ...Array.from({ length: 26 }, (_, i) => "paging-node-" + String(i + 1).padStart(2, "0"))];
  assert.deepEqual(await pageNames(), expectedPageNames.slice(0, 10));
  await click("下一页");
  await contains("第 2 / 3 页");
  assert.deepEqual(await pageNames(), expectedPageNames.slice(10, 20));
  await click("下一页");
  await contains("第 3 / 3 页");
  assert.deepEqual(await pageNames(), expectedPageNames.slice(20));
  extraDemoNodes = 1;
  await click("刷新观察");
  await contains("匹配 2 / 共 2 条记录");
  await contains("第 1 / 1 页");
  assert.deepEqual(await pageNames(), expectedPageNames.slice(0, 2));
  assert.equal(await evaluate("[...document.querySelectorAll('.resource-list-pagination button')].every(button => button.disabled)"), true);
  extraDemoNodes = 0;
  console.log("react_console_pagination=PASS source=synthetic pages=3 shrink=verified physical_gpu=false");

  mode = "live";
  await navigate("/live.html");
  await contains("管理员登录");
  await absent("fixture-worker");
  const fillLogin = (username = "fixture-admin", password = "fixture-password") => browser.fillLogin(username, password);
  await fillLogin();
  await contains("Live 会话与项目范围已验证");
  assert.equal(await evaluate("document.cookie.includes('ccp_fixture') || localStorage.length || sessionStorage.length"), 0);
  await contains("查看节点");
  let dashboardRelease;
  hold = new Promise(resolve => { dashboardRelease = resolve; });
  forbidden = true;
  await click("刷新观察");
  try {
    await contains("正在验证数据源与观察快照");
    for (const label of ["查看集群", "查看节点", "查看 GPU 资源上报"]) await absent(label);
    await absent("fixture-project");
  } finally {
    dashboardRelease();
    hold = undefined;
  }
  await contains("诊断代码：FORBIDDEN");
  for (const label of ["查看集群", "查看节点", "查看 GPU 资源上报"]) await absent(label);
  forbidden = false;
  await click("重新验证");
  await contains("查看节点");
  await click("查看节点");
  await contains("fixture-worker");
  await click("Dashboard");
  await contains("查看 GPU 资源上报");
  console.log("react_dashboard_navigation=PASS demo=verified live_withdrawal=verified recovery=verified narrow_layout=verified");
  await click("Workloads");
  await contains("API_UNAVAILABLE");
  assert.equal(await evaluate("[...document.querySelectorAll('.workload-actions button')].length === 2 && [...document.querySelectorAll('.workload-actions button')].every(b => b.disabled)"), true);
  assert.equal(await evaluate("performance.getEntriesByType('resource').some(e => new URL(e.name).pathname.startsWith('/api/v1/workloads'))"), false);
  await click("Clusters");
  await contains("fixture-worker");
  await click("GPUs");
  await evaluate("document.querySelector('tbody details summary').click()");
  assert.equal(await evaluate("document.querySelector('tbody details').open"), true);
  await contains("来源：kubernetes/core/v1/node.status");
  await searchResources("fixture-worker");
  await filterCluster("fixture-cluster");
  await contains("匹配 1 / 共 1 条记录");
  let release;
  hold = new Promise((resolve) => { release = resolve; });
  forbidden = true;
  await click("刷新观察");
  await contains("正在验证数据源与观察快照");
  assert.equal(await evaluate("document.querySelector('.resource-list-controls')"), null);
  await absent("fixture-worker");
  await absent("fixture-project");
  assert.equal(await evaluate("document.querySelector('tbody details')"), null);
  release();
  hold = undefined;
  await contains("诊断代码：FORBIDDEN");
  assert.equal(await evaluate("document.querySelector('input[type=search]')"), null);
  await absent("fixture-project");
  assert.equal(await evaluate("document.querySelector('tbody details')"), null);
  forbidden = false;
  duplicate = true;
  await click("重新验证");
  await contains("诊断代码：OBSERVATION_CONFLICT");
  await absent("fixture-worker");
  duplicate = false;
  await click("重新验证");
  await contains("fixture-worker");
  assert.equal(await evaluate("document.querySelector('.resource-list-controls input').value"), "");
  assert.equal(await evaluate("document.querySelectorAll('.resource-list-controls select')[2].value"), "");
  console.log("react_cluster_filter=PASS demo=verified live_withdrawal=verified recovery=verified");
  await click("Clusters");
  await searchResources("NODE-UID");
  await filterCluster("fixture-cluster");
  await contains("fixture-worker");
  await evaluate("document.querySelector('tbody .node-evidence summary').click()");
  await contains("来源：kubernetes/core/v1/node.status");
  await contains("主机与物理设备身份：未取得独立证据");
  hold = new Promise((resolve) => { release = resolve; });
  forbidden = true;
  await click("刷新观察");
  await contains("正在验证数据源与观察快照");
  assert.equal(await evaluate("document.querySelector('tbody .node-evidence')"), null);
  assert.equal(await evaluate("document.querySelector('.resource-list-controls')"), null);
  await absent("fixture-worker");
  release();
  hold = undefined;
  await contains("诊断代码：FORBIDDEN");
  assert.equal(await evaluate("document.querySelector('tbody .node-evidence')"), null);
  forbidden = false;
  await click("重新验证");
  await contains("fixture-worker");
  assert.equal(await evaluate("document.querySelector('tbody .node-evidence').open"), false);
  assert.equal(await evaluate("document.querySelector('.resource-list-controls input').value"), "");
  assert.equal(await evaluate("document.querySelectorAll('.resource-list-controls select')[2].value"), "");
  await evaluate("document.querySelector('tbody .node-evidence summary').click()");
  await evaluate("window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }))");
  await absent("fixture-worker");
  assert.equal(await evaluate("document.querySelector('tbody .node-evidence')"), null);
  console.log("react_node_list_evidence=PASS search=verified withdrawal=verified recovery=verified pagehide=verified");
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
    // UI withdrawal precedes the asynchronous server-side CSRF revocation.
    // Verify the server session is actually gone before testing observations.
    await until(async () => (await evaluate("fetch('/api/v1/console/session', {cache:'no-store'}).then(r => r.status)")) === 401, "Go server-side logout");
    assert.equal(await status(), 401);
    assert.ok(kubeReads > 0);
    console.log("react_console_go_live=PASS anonymous=401 login=verified denied_upstream=403 withdrawal=verified recovery=verified logout=401 kubernetes=fixture physical_gpu=false production_package=false");
  }
  assert.deepEqual(exceptions, [], "uncaught browser exceptions");
  console.log("react_console_chromium=PASS backend=https-fixture dev_proxy=PASS physical_gpu=false production_package=false");
} finally {
  await browser?.close();
  for (const handle of [goVite, go, vite]) {
    if (handle && handle.exitCode === null && handle.signalCode === null) {
      const closed = once(handle, "close");
      handle.kill("SIGTERM");
      await Promise.race([closed, sleep(3000)]);
      if (handle.exitCode === null && handle.signalCode === null) handle.kill("SIGKILL");
    }
  }
  server?.closeAllConnections();
  if (server) await new Promise((done) => server.close(done));
  await rm(profile, { recursive: true, force: true });
}
