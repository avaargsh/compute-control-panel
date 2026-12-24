// Shared loopback-only Chromium driver for disposable browser acceptance.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

export const sleep = (ms) => new Promise((done) => setTimeout(done, ms));

export async function until(fn, label, timeout = 12_000) {
  const end = Date.now() + timeout;
  while (Date.now() < end) {
    if (await fn()) return;
    await sleep(50);
  }
  throw new Error("Browser condition not met: " + label);
}

export async function launchChromium(chrome, pin) {
  assert.ok(chrome, "pass the Chromium executable");
  assert.ok(pin === undefined || /^[A-Za-z0-9+/]{43}=$/.test(pin), "only a disposable TLS SPKI pin is accepted");
  const profile = await mkdtemp(join(tmpdir(), "ccp-react-chromium-"));
  let child, ws;
  async function close() {
    ws?.close();
    if (child && child.exitCode === null && child.signalCode === null) {
      child.kill("SIGTERM");
      await Promise.race([once(child, "close"), sleep(3000)]);
    }
    await rm(profile, { recursive: true, force: true });
  }
  try {
    child = spawn(chrome, ["--headless=new", "--no-first-run", "--disable-background-networking",
      "--disable-component-update", "--disable-dev-shm-usage", "--remote-debugging-address=127.0.0.1",
      "--remote-debugging-port=0", "--user-data-dir=" + profile,
      ...(pin ? ["--ignore-certificate-errors-spki-list=" + pin] : []), "about:blank"],
    { stdio: ["ignore", "ignore", "pipe"] });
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
        if (!Number.isInteger(port) || port < 1 || port > 65535) return false;
        const pages = await (await fetch("http://127.0.0.1:" + port + "/json/list", {
          redirect: "error", signal: AbortSignal.timeout(1000),
        })).json();
        endpoint = pages.find((page) => page.type === "page")?.webSocketDebuggerUrl;
        const url = new URL(endpoint);
        return url.protocol === "ws:" && url.hostname === "127.0.0.1" &&
          Number(url.port) === port && url.pathname.startsWith("/devtools/page/");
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
    async function navigate(url) {
      assert.match(url, /^https?:\/\/127\.0\.0\.1:\d+\//, "only loopback browser navigation");
      const result = await send("Page.navigate", { url });
      assert.equal(result.errorText, undefined);
    }
    async function fillLogin(username, password) {
      await evaluate(`(() => {
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set;
        for (const [input, value] of [[document.querySelector('input[autocomplete=username]'), ${JSON.stringify(username)}],
          [document.querySelector('input[type=password]'), ${JSON.stringify(password)}]]) {
          setter.call(input, value); input.dispatchEvent(new Event("input", { bubbles: true }));
        }
      })()`);
      await click("登录并读取授权资源");
    }
    await send("Runtime.enable");
    await send("Page.enable");
    return { send, evaluate, body, contains, absent, click, navigate, fillLogin, exceptions, close };
  } catch (error) {
    await close();
    throw error;
  }
}
