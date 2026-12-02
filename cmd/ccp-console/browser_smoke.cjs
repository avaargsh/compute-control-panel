"use strict";

// Real browser + actual Go Console handler. The Go fixture supplies the
// Kubernetes API and pins only its disposable Console TLS public key.
const assert = require("node:assert/strict");
const { spawn } = require("node:child_process");
const { once } = require("node:events");
const fs = require("node:fs/promises");
const os = require("node:os");
const path = require("node:path");
const [chrome, origin, pin, kindNode, activeToken, deniedToken] = process.argv.slice(2);
const kind = kindNode !== undefined;
const expectedNode = kind ? kindNode : "browser-live-node";
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

async function until(predicate, label, timeout = 10000) {
  const end = Date.now() + timeout;
  while (Date.now() < end) {
    if (await predicate()) return;
    await sleep(50);
  }
  throw new Error("browser condition not met: " + label);
}

async function main() {
  assert.equal(typeof WebSocket, "function", "Node with native WebSocket required");
  assert.ok(kind ? (process.argv.length === 8 && kindNode && path.isAbsolute(activeToken) && path.isAbsolute(deniedToken) && activeToken !== deniedToken) : process.argv.length === 5, "invalid browser smoke mode");
  assert.match(origin, /^https:\/\/127\.0\.0\.1:\d+$/);
  const profile = await fs.mkdtemp(path.join(os.tmpdir(), "ccp-browser-"));
  const child = spawn(chrome, [
    "--headless=new", "--no-first-run", "--no-default-browser-check",
    "--disable-background-networking", "--disable-component-update", "--disable-dev-shm-usage",
    "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0",
    "--user-data-dir=" + profile, "--ignore-certificate-errors-spki-list=" + pin, "about:blank",
  ], { stdio: ["ignore", "ignore", "pipe"] });
  let ws, launchError, stderr = "";
  let ready = false;
  child.stderr.setEncoding("utf8");
  child.stderr.on("data", chunk => { stderr = (stderr + chunk).slice(-8192); });
  child.on("error", error => { launchError = error; });
  const closed = once(child, "close").catch(() => {});
  try {
    let tab;
    // Wait for both the port file and the actual page target; a port file
    // alone is not browser readiness. No test retries or sandbox bypass.
    await until(async () => {
      if (launchError) throw launchError;
      if (child.exitCode !== null || child.signalCode !== null) {
        throw new Error("browser exited at launch: code=" + child.exitCode + " signal=" + child.signalCode);
      }
      try {
        const port = Number((await fs.readFile(path.join(profile, "DevToolsActivePort"), "utf8")).split("\n")[0]);
        if (!Number.isInteger(port) || port < 1 || port > 65535) return false;
        const response = await fetch("http://127.0.0.1:" + port + "/json/list", {
          redirect: "error", signal: AbortSignal.timeout(1000),
        });
        if (!response.ok) return false;
        const targets = await response.json();
        tab = targets.find(target => target.type === "page");
        if (!tab?.webSocketDebuggerUrl) return false;
        const endpoint = new URL(tab.webSocketDebuggerUrl);
        return endpoint.protocol === "ws:" && endpoint.hostname === "127.0.0.1" &&
          Number(endpoint.port) === port && endpoint.pathname.startsWith("/devtools/page/");
      } catch { return false; }
    }, "DevTools endpoint", 25000);
    ready = true;
    ws = new WebSocket(tab.webSocketDebuggerUrl);
    await Promise.race([once(ws, "open"), sleep(5000).then(() => { throw Error("DevTools connect timeout"); })]);
    let id = 0;
    const pending = new Map();
    const exceptions = [];
    const observationStatuses = [];
    ws.addEventListener("message", event => {
      const data = JSON.parse(event.data);
      if (data.method === "Runtime.exceptionThrown") exceptions.push(data.method);
      if (data.method === "Network.responseReceived" &&
          data.params?.response?.url === origin + "/api/v1/observations") {
        observationStatuses.push(data.params.response.status);
      }
      if (!pending.has(data.id)) return;
      const done = pending.get(data.id);
      pending.delete(data.id);
      if (data.error) done.reject(new Error("DevTools command failed"));
      else done.resolve(data.result);
    });
    const send = (method, params = {}) => new Promise((resolve, reject) => {
      const request = ++id;
      pending.set(request, { resolve, reject });
      ws.send(JSON.stringify({ id: request, method, params }));
    });
    async function evaluate(expression) {
      const result = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
      if (result.exceptionDetails) throw new Error("browser evaluation failed");
      return result.result.value;
    }
    const byID = id => "document.getElementById(" + JSON.stringify(id) + ")";
    const connection = () => evaluate(byID("connection") + "?.textContent");
    const view = () => evaluate(byID("view") + "?.textContent");
    await send("Runtime.enable");
    await send("Page.enable");
    await send("Network.enable");
    const navigation = await send("Page.navigate", { url: origin + "/" });
    assert.equal(navigation.errorText, undefined, "navigation failed");
    await until(async () => (await connection())?.includes("Live 会话或数据读取失败"), "anonymous denied");
    assert.equal(await evaluate("document.body.dataset.mode"), "live");
    assert.ok(!(await view()).includes(expectedNode));
    await evaluate(byID("username") + '.value="admin";' + byID("password") + '.value="browser-fixture-password";' + byID("login") + ".click()");
    await until(async () => (await connection()) === "Live 数据已验证", "authenticated live observation");
    assert.equal(await evaluate(byID("password") + ".value"), "");
    assert.ok((await view()).includes(expectedNode));
    await evaluate('document.querySelector(\'[data-page="clusters"]\').click()');
    assert.ok((await view()).includes(expectedNode));
    await evaluate('document.querySelector(\'[data-page="gpus"]\').click()');
    const gpu = await view();
    if (kind) {
      assert.ok(gpu.includes("没有可显示的观察记录") && gpu.includes("未上报"), "missing GPU quantities must not become zero");
      assert.ok(!gpu.includes("ccp-browser.example/gpu"), "unexpected GPU resource");
      // Replace only the test-owned token copy; the denied identity must be
      // rejected by the actual Kubernetes API on the following refresh.
      await fs.copyFile(activeToken, activeToken + ".allowed", require("node:fs").constants.COPYFILE_EXCL);
      await fs.chmod(activeToken + ".allowed", 0o600);
      await fs.copyFile(deniedToken, activeToken + ".next", require("node:fs").constants.COPYFILE_EXCL);
      await fs.chmod(activeToken + ".next", 0o600);
      await fs.rename(activeToken + ".next", activeToken);
      // Observe the node on the same page before and after the failed refresh.
      await evaluate('document.querySelector(\'[data-page="clusters"]\').click()');
      assert.ok((await view()).includes(expectedNode));
    } else {
      assert.ok(gpu.includes("nvidia.com/gpu") && gpu.includes("Allocatable") && gpu.includes("非空闲数"), "GPU resource rendering");
      assert.ok(gpu.includes("4") && gpu.includes("3"), "fixture resource counts");
    }
    const beforeRefresh = observationStatuses.length;
    await evaluate(byID("refresh") + ".click()");
    await until(async () => (await connection())?.includes("Live 会话或数据读取失败"), "upstream denial");
    await until(() => observationStatuses.slice(beforeRefresh).includes(502), "observation source failure HTTP 502");
    assert.ok(!(await view()).includes("nvidia.com/gpu"), "old resource retained");
    assert.ok(!(await view()).includes(expectedNode), "old node retained");
    assert.ok((await view()).includes("没有模拟数据回退"), "missing no-fallback warning");
    if (kind) {
      await fs.rename(activeToken + ".allowed", activeToken);
      const beforeRecovery = observationStatuses.length;
      await evaluate(byID("refresh") + ".click()");
      await until(async () => (await connection()) === "Live 数据已验证", "restored authorized read");
      await until(() => observationStatuses.slice(beforeRecovery).includes(200), "restored HTTP 200");
      assert.ok((await view()).includes(expectedNode), "node missing after credential recovery");
    }
    await evaluate(byID("logout") + ".click()");
    await until(async () => (await connection()) === "已退出登录", "logout");
    assert.equal(await evaluate('fetch("/api/v1/console/session", {cache:"no-store"}).then(r=>r.status)'), 401);
    assert.equal(await evaluate("localStorage.length + sessionStorage.length"), 0);
    assert.deepEqual(exceptions, [], "uncaught browser exceptions");
    console.log(kind ? "live_console_kind_chromium=PASS upstream=real-kind rbac=denied no_gpu=true physical_gpu=false" : "live_console_chromium=PASS upstream=fixture physical_gpu=false");
  } catch (error) {
    if (!ready) console.error("Chromium startup failed; stderr tail:", stderr || "(empty)");
    throw error;
  } finally {
    if (ws) ws.close();
    child.kill();
    await Promise.race([closed, sleep(3000)]);
    await fs.rm(profile, { recursive: true, force: true, maxRetries: 3 });
  }
}

main().catch(error => { console.error(error.message); process.exitCode = 1; });
