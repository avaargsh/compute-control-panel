// Standalone opt-in Go binaries. The generated frontend directory must not
// exist during this test; the binaries run with an empty PATH in a temp cwd.
import assert from "node:assert/strict";
import { execFile, execFileSync, spawn } from "node:child_process";
import { createHash, X509Certificate } from "node:crypto";
import { once } from "node:events";
import { existsSync } from "node:fs";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { createServer, request } from "node:https";
import { createServer as createPortProbe } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { sleep, until } from "./chromium.mjs";

const [chrome, demoBinary, liveBinary, plainDemo, plainLive] = process.argv.slice(2).map(value => resolve(value));
assert.ok(chrome && demoBinary && liveBinary && plainDemo && plainLive);
assert.equal(existsSync(new URL("../dist", import.meta.url)), false, "remove generated frontend before standalone acceptance");
const runFile = promisify(execFile);
const cwd = await mkdtemp(join(tmpdir(), "ccp-react-embedded-"));
const processOptions = { cwd, env: { PATH: "" }, timeout: 15_000 };
const processes = new Set();
let upstream, reads = 0;

async function port() {
  const probe = createPortProbe();
  await new Promise((done, reject) => probe.listen(0, "127.0.0.1", done).once("error", reject));
  const number = probe.address().port;
  await new Promise((done) => probe.close(done));
  return number;
}
async function start(binary, args, ready) {
  const proc = spawn(binary, args, { cwd, env: { PATH: "" }, stdio: ["ignore", "pipe", "pipe"] });
  processes.add(proc);
  let log = "", error;
  proc.on("error", value => { error = value; });
  for (const stream of [proc.stdout, proc.stderr]) {
    stream.on("data", chunk => { log = (log + chunk).slice(-4000); });
  }
  await until(() => {
    if (error) throw error;
    assert.equal(proc.exitCode, null, log);
    return log.includes(ready);
  }, ready, 15_000);
  return proc;
}
async function stop(proc) {
  if (proc.exitCode === null && proc.signalCode === null) {
    const closed = once(proc, "close");
    proc.kill("SIGTERM");
    await Promise.race([closed, sleep(5000)]);
    if (proc.exitCode === null && proc.signalCode === null) {
      proc.kill("SIGKILL");
      await closed;
    }
  }
  processes.delete(proc);
  assert.equal(proc.exitCode, 0, "clean SIGTERM shutdown");
}
async function browser(mode, origin, pin = "") {
  const script = fileURLToPath(new URL("./go-handler-smoke.mjs", import.meta.url));
  const { stdout } = await runFile(process.execPath, [script, chrome, mode, origin, pin, "embedded"], {
    cwd, timeout: 80_000,
  });
  assert.match(stdout, new RegExp("react_embedded_" + mode + "=PASS"));
  process.stdout.write(stdout);
}
function trustedGet(url, ca) {
  return new Promise((done, reject) => {
    const req = request(url, { ca, timeout: 3000 }, res => {
      let body = "";
      res.setEncoding("utf8");
      res.on("data", chunk => { body += chunk; });
      res.on("end", () => done({ status: res.statusCode, body }));
    });
    req.on("timeout", () => req.destroy(Error("request timed out")));
    req.on("error", reject);
    req.end();
  });
}

try {
  // Verify the default, untagged binary refuses explicit React selection.
  await assert.rejects(runFile(plainDemo, ["-ui-react", "-addr", "127.0.0.1:0"], processOptions),
    err => err.code === 1 && err.stderr.includes("React Console is not embedded"));
  // A tagged Demo still defaults to legacy UI, even with no frontend files.
  const demoAddr = "127.0.0.1:" + await port();
  let demo = await start(demoBinary, ["-addr", demoAddr], "synthetic observations only");
  const demoOrigin = "http://" + demoAddr;
  await until(async () => {
    try { return (await (await fetch(demoOrigin)).text()).includes("/assets/app.js"); }
    catch { return false; }
  }, "legacy Demo default");
  await stop(demo);
  demo = await start(demoBinary, ["-addr", demoAddr, "-ui-react"], "synthetic observations only");
  await browser("demo", demoOrigin);
  await stop(demo);

  const key = join(cwd, "key.pem"), cert = join(cwd, "cert.pem");
  execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
    "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", key, "-out", cert],
    { stdio: "ignore" });
  const certificate = await readFile(cert);
  const pin = createHash("sha256").update(new X509Certificate(certificate).publicKey.export({ type: "spki", format: "der" })).digest("base64");
  const token = join(cwd, "token"), verifier = join(cwd, "verifier");
  // Public test-only bcrypt verifier for browser-fixture-password.
  await writeFile(token, "browser-fixture-token", { mode: 0o600 });
  await writeFile(verifier, "$2a$10$xdkK0y76s18Ev4RnidufHuBkjJjCZwHloFJWlXt82hqf6S0zjlE96\n", { mode: 0o600 });
  upstream = createServer({ key: await readFile(key), cert: certificate }, (req, res) => {
    reads++;
    if (req.method !== "GET" || req.url !== "/api/v1/nodes?limit=100" ||
        req.headers.authorization !== "Bearer browser-fixture-token" || reads === 2) {
      res.writeHead(403).end();
      return;
    }
    res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify({
      metadata: { resourceVersion: "42" },
      items: [{ metadata: { name: "browser-react-node", uid: "uid-react", resourceVersion: "42" },
        status: { conditions: [{ type: "Ready", status: "True" }],
          capacity: { "nvidia.com/gpu": "0", "huawei.com/Ascend910": "4" },
          allocatable: { "nvidia.com/gpu": "0", "huawei.com/Ascend910": "3" } } }],
    }));
  });
  await new Promise((done, reject) => upstream.listen(0, "127.0.0.1", done).once("error", reject));
  const liveAddr = "127.0.0.1:" + await port();
  const origin = "https://" + liveAddr;
  const args = ["-addr", liveAddr, "-tls-cert", cert, "-tls-key", key,
    "-admin-user", "admin", "-admin-bcrypt-file", verifier, "-tenant", "tenant-a",
    "-project", "project-a", "-cluster", "cluster-a",
    "-kube-api", "https://127.0.0.1:" + upstream.address().port, "-kube-ca", cert,
    "-kube-token-file", token, "-gpu-resources", "nvidia.com/gpu,huawei.com/Ascend910"];
  await assert.rejects(runFile(plainLive, [...args, "-ui-react", "-check-config"], processOptions),
    err => err.code === 1 && err.stderr.includes("React Console is not embedded"));
  await assert.rejects(runFile(liveBinary, [...args, "-ui-react", "-ui-enable"], processOptions),
    err => err.code === 2 && err.stderr.includes("mutually exclusive"));
  await assert.rejects(runFile(liveBinary, [...args, "-ui-react", "-gpu-reference-enable"], processOptions),
    err => err.code === 2 && err.stderr.includes("mutually exclusive"));
  const preflight = await runFile(liveBinary, [...args, "-ui-react", "-check-config"], processOptions);
  assert.match(preflight.stderr, /console local configuration valid/);
  assert.equal(reads, 0);
  let live = await start(liveBinary, args, "console HTTPS listener bound");
  assert.equal((await trustedGet(origin, certificate)).status, 404);
  await stop(live);
  live = await start(liveBinary, [...args, "-ui-enable"], "console HTTPS listener bound");
  const legacy = await trustedGet(origin, certificate);
  assert.equal(legacy.status, 200);
  assert.match(legacy.body, /\/assets\/app\.js/);
  await stop(live);
  live = await start(liveBinary, [...args, "-ui-react"], "console HTTPS listener bound");
  await browser("live", origin, pin);
  assert.equal(reads, 3, "only authenticated inventory reads, including denied upstream and recovery");
  await stop(live);
  console.log("react_embedded_binaries=PASS assets_at_runtime=false node_at_runtime=false legacy_defaults=verified preflight=verified physical_gpu=false");
} finally {
  for (const child of processes) {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
  }
  upstream?.closeAllConnections();
  if (upstream?.listening) await new Promise(done => upstream.close(done));
  await rm(cwd, { recursive: true, force: true });
}
