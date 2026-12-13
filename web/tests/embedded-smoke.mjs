// Standalone opt-in Go binaries. The generated frontend directory must not
// exist during this test; the binaries run with an empty PATH in a temp cwd.
// An optional image reruns the same contract against the packaged containers.
import assert from "node:assert/strict";
import { execFile, execFileSync, spawn } from "node:child_process";
import { createHash, X509Certificate } from "node:crypto";
import { once } from "node:events";
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { createServer, request } from "node:https";
import { createServer as createPortProbe } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { sleep, until } from "./chromium.mjs";

const [chrome, demoBinary, liveBinary, plainDemo, plainLive] = process.argv.slice(2, 7).map(value => resolve(value));
const [image] = process.argv.slice(7);
assert.ok(process.argv.length === 7 || process.argv.length === 8);
if (image) {
  assert.match(image, /^ccp-react-preview:[0-9a-f]{40}$/);
  assert.ok(process.getuid() !== 0 && process.getgid() !== 0, "fixture owner must be nonroot");
}
assert.ok(chrome && demoBinary && liveBinary && plainDemo && plainLive);
assert.equal(existsSync(new URL("../dist", import.meta.url)), false, "remove generated frontend before standalone acceptance");
const runFile = promisify(execFile);
const cwd = await mkdtemp(join(tmpdir(), "ccp-react-embedded-"));
const processOptions = { cwd, env: { PATH: "" }, timeout: 15_000 };
const processes = new Set();
const containers = new Map();
const names = new Set();
const credentials = join(cwd, "credentials");
let sequence = 0;
const imageRoot = "/opt/ccp-react-preview/bin/";
const dockerOptions = { cwd, timeout: 30_000 };
function containerArgs(binary, args, name) {
  const live = binary === liveBinary;
  assert.ok(live || binary === demoBinary);
  return ["run", "--pull", "never", ...(name ? ["--name", name] : ["--rm"]),
    "--network", "host", "--read-only", "--cap-drop", "ALL",
    "--security-opt", "no-new-privileges",
    // Fixture secret files remain 0600, owned by the unprivileged runner.
    ...(live ? ["--user", process.getuid() + ":" + process.getgid(),
      "--mount", "type=bind,src=" + credentials + ",dst=/credentials,readonly"] : []),
    "--entrypoint", imageRoot + (live ? "ccp-console" : "ccp-demo"), image,
    ...args.map(arg => live && arg.startsWith(credentials + "/") ? "/credentials/" + arg.slice(credentials.length + 1) : arg)];
}
function invoke(binary, args) {
  if (image && (binary === demoBinary || binary === liveBinary)) {
    return runFile("docker", containerArgs(binary, args), dockerOptions);
  }
  return runFile(binary, args, processOptions);
}
async function inspectContainer(name, live) {
  const { stdout } = await runFile("docker", ["inspect", name], dockerOptions);
  const [c] = JSON.parse(stdout);
  assert.equal(c.Config.User, live ? process.getuid() + ":" + process.getgid() : "65532:65532");
  assert.equal(c.HostConfig.NetworkMode, "host");
  assert.equal(c.HostConfig.ReadonlyRootfs, true);
  assert.equal(c.HostConfig.Privileged, false);
  assert.deepEqual(c.HostConfig.CapDrop, ["ALL"]);
  assert.ok(c.HostConfig.SecurityOpt.some(opt => opt === "no-new-privileges" || opt === "no-new-privileges:true"));
  assert.deepEqual(c.Mounts.map(m => [m.Type, m.Source, m.Destination, m.RW]),
    live ? [["bind", credentials, "/credentials", false]] : []);
}
let upstream, reads = 0;

async function port() {
  const probe = createPortProbe();
  await new Promise((done, reject) => probe.listen(0, "127.0.0.1", done).once("error", reject));
  const number = probe.address().port;
  await new Promise((done) => probe.close(done));
  return number;
}
async function start(binary, args, ready) {
  const name = image ? "ccp-react-smoke-" + process.pid + "-" + (++sequence) : undefined;
  if (name) names.add(name);
  const proc = spawn(name ? "docker" : binary, name ? containerArgs(binary, args, name) : args,
    { cwd, ...(name ? {} : { env: { PATH: "" } }), stdio: ["ignore", "pipe", "pipe"] });
  if (name) containers.set(proc, name);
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
  if (name) await inspectContainer(name, binary === liveBinary);
  return proc;
}
async function stop(proc) {
  if (proc.exitCode === null && proc.signalCode === null) {
    const closed = once(proc, "close");
    const name = containers.get(proc);
    if (name) await runFile("docker", ["stop", "--time", "10", name], dockerOptions);
    else proc.kill("SIGTERM");
    await Promise.race([closed, sleep(5000)]);
    if (proc.exitCode === null && proc.signalCode === null) {
      proc.kill("SIGKILL");
      await closed;
    }
  }
  processes.delete(proc);
  assert.equal(proc.exitCode, 0, "clean SIGTERM shutdown");
  const name = containers.get(proc);
  if (name) {
    const { stdout } = await runFile("docker", ["inspect", "--format", "{{.State.ExitCode}}", name], dockerOptions);
    assert.equal(stdout.trim(), "0", "container process exited cleanly");
    await runFile("docker", ["rm", name], dockerOptions);
    names.delete(name);
    containers.delete(proc);
  }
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
  if (image) {
    await assert.rejects(invoke(demoBinary, ["-addr", "0.0.0.0:8081", "-ui-react"]),
      err => err.code === 1 && err.stderr.includes("must bind explicitly to 127.0.0.1"));
  }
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

  await mkdir(credentials, { mode: 0o700 });
  const key = join(credentials, "key.pem"), cert = join(credentials, "cert.pem");
  execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
    "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", key, "-out", cert],
    { stdio: "ignore" });
  const certificate = await readFile(cert);
  const pin = createHash("sha256").update(new X509Certificate(certificate).publicKey.export({ type: "spki", format: "der" })).digest("base64");
  const token = join(credentials, "token"), verifier = join(credentials, "verifier");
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
  await assert.rejects(invoke(liveBinary, [...args, "-ui-react", "-ui-enable"]),
    err => err.code === 2 && err.stderr.includes("mutually exclusive"));
  // Explicit opt-in does not authorize an incomplete scope or source.
  for (const extra of [[], ["-check-config"]]) {
    await assert.rejects(invoke(liveBinary, [...args, "-ui-react", "-gpu-reference-enable", ...extra]), err => {
      assert.equal(err.code, 1);
      assert.match(err.stderr, /GPU reference configuration requires complete fixed scope and local source/);
      return true;
    });
  }
  assert.equal(reads, 0, "incomplete reference configuration must not contact Kubernetes");
  if (image) {
    await assert.rejects(invoke(liveBinary, ["-addr", "0.0.0.0:8443", ...args.slice(2), "-ui-react", "-check-config"]),
      err => err.code === 1 && err.stderr.includes("must bind explicitly to 127.0.0.1"));
  }
  // Both installation checks must work even while the configured Console
  // port is occupied: they never start a listener or a browser session.
  const occupied = createPortProbe();
  await new Promise((done, reject) => occupied.listen(Number(liveAddr.split(":")[1]), "127.0.0.1", done).once("error", reject));
  try {
    const preflight = await invoke(liveBinary, [...args, "-ui-react", "-check-config"]);
    assert.match(preflight.stderr, /console local configuration valid/);
    assert.equal(reads, 0, "offline configuration check must not contact Kubernetes");
    const online = await invoke(liveBinary, [...args, "-ui-react", "-check-node-source"]);
    assert.match(online.stderr, /console Node source read verified/);
    assert.match(online.stderr, /\bnodes=1\b/);
    assert.match(online.stderr, /\bgpu_reports=2\b/);
    assert.match(online.stderr, /\bphysical_gpu_verified=false\b/);
    assert.doesNotMatch(online.stderr, /browser-react-node|uid-react|browser-fixture-token/);
    assert.equal(reads, 1);
    // The fixture denies exactly the second request, then recovers.
    await assert.rejects(invoke(liveBinary, [...args, "-ui-react", "-check-node-source"]), err => {
      assert.equal(err.code, 1);
      assert.match(err.stderr, /reason_code=SOURCE_PERMISSION\b/);
      assert.doesNotMatch(err.stderr, /\bnodes=|\bgpu_reports=|browser-react-node|uid-react|browser-fixture-token/);
      return true;
    });
    assert.equal(reads, 2);
    const recovered = await invoke(liveBinary, [...args, "-ui-react", "-check-node-source"]);
    assert.match(recovered.stderr, /console Node source read verified/);
    assert.match(recovered.stderr, /\bnodes=1\b/);
    assert.match(recovered.stderr, /\bgpu_reports=2\b/);
    assert.equal(reads, 3);
    await assert.rejects(invoke(liveBinary, [...args, "-ui-react", "-check-config", "-check-node-source"]),
      err => err.code === 2 && err.stderr.includes("mutually exclusive"));
    assert.equal(reads, 3, "invalid preflight flags must not contact Kubernetes");
    console.log("react_setup_preflight=PASS offline_no_read=verified online_counts=verified denial=verified recovery=verified occupied_port=verified physical_gpu=false");
  } finally {
    await new Promise(done => occupied.close(done));
  }
  // Reset only the fixture's request counter to exercise the independent
  // authenticated browser sequence (success, denial, recovery) below.
  reads = 0;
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
  console.log(image
    ? "react_container=PASS nonroot=verified readonly=verified wildcard=denied tls=verified session=verified legacy_defaults=verified preflight=verified physical_gpu=false production=false"
    : "react_embedded_binaries=PASS assets_at_runtime=false node_at_runtime=false legacy_defaults=verified preflight=verified physical_gpu=false");
} finally {
  for (const name of names) {
    await runFile("docker", ["rm", "-f", name], dockerOptions).catch(() => {});
  }
  for (const child of processes) {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
  }
  upstream?.closeAllConnections();
  if (upstream?.listening) await new Promise(done => upstream.close(done));
  await rm(cwd, { recursive: true, force: true });
}
