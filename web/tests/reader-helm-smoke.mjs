// One actual browser session through a real, isolated Helm reader lifecycle.
// The browser never receives the kubeconfig or the Kubernetes bearer tokens.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { copyFile, chmod, rename } from "node:fs/promises";
import { join } from "node:path";
import { launchChromium, until } from "./chromium.mjs";

const [chrome, pin, work, chart] = process.argv.slice(2);
assert.equal(process.env.CCP_DISPOSABLE_KIND_SMOKE, "1");
assert.equal(process.env.KUBECONFIG, join(work, "kubeconfig"));
assert.match(pin, /^[A-Za-z0-9+/]{43}=$/);
const origin = "https://127.0.0.1:18445";
const a = "ccp-reader-a", b = "ccp-reader-b", release = "ccp-reader", account = release + "-reader";
const command = (tool, ...args) => execFileSync(tool, args, { encoding: "utf8", timeout: 90_000 }).trim();
const kube = (...args) => command("kubectl", ...args);
const helm = (...args) => command("helm", ...args);
assert.equal(kube("config", "current-context"), "kind-ccp-react-reader-helm-smoke");
const [node] = JSON.parse(kube("get", "nodes", "-o", "json")).items;
assert.ok(node.metadata.name && node.metadata.uid);
const role = ns => ns + "." + release + ".ccp-node-reader";
function allowed(ns, verb, resource, expected) {
  const args = ["auth", "can-i", verb, resource, "--as=system:serviceaccount:" + ns + ":" + account, "--all-namespaces"];
  if (expected) assert.equal(kube(...args), "yes");
  else assert.throws(() => kube(...args), error => error.status === 1 && error.stdout.trim() === "no");
}
function scope(ns) {
  const sa = JSON.parse(kube("-n", ns, "get", "sa", account, "-o", "json"));
  assert.equal(sa.automountServiceAccountToken, false);
  assert.deepEqual(JSON.parse(kube("get", "clusterrole", role(ns), "-o", "json")).rules,
    [{ apiGroups: [""], resources: ["nodes"], verbs: ["list"] }]);
  const binding = JSON.parse(kube("get", "clusterrolebinding", role(ns), "-o", "json"));
  assert.deepEqual(binding.subjects, [{ kind: "ServiceAccount", name: account, namespace: ns }]);
  assert.deepEqual(binding.roleRef, { apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: role(ns) });
  allowed(ns, "list", "nodes", true);
  for (const verb of ["get", "watch", "create", "update", "patch", "delete"]) allowed(ns, verb, "nodes", false);
  for (const resource of ["pods", "secrets", "deployments"]) allowed(ns, "list", resource, false);
  return sa.metadata.uid;
}
function history(ns, revision) {
  const revisions = JSON.parse(helm("history", release, "--namespace", ns, "-o", "json"));
  assert.equal(Number(revisions.at(-1).revision), revision);
  assert.equal(revisions.at(-1).status, "deployed");
}
function uninstall(ns) {
  helm("uninstall", release, "--namespace", ns, "--wait");
  assert.equal(kube("-n", ns, "get", "sa", account, "--ignore-not-found", "-o", "name"), "");
  for (const resource of ["clusterrole", "clusterrolebinding"]) {
    assert.equal(kube("get", resource, role(ns), "--ignore-not-found", "-o", "name"), "");
  }
  allowed(ns, "list", "nodes", false);
}
const identity = scope(a), survivor = scope(b);
history(a, 1);
history(b, 1);
async function replaceToken(name) {
  // Replace through the directory bind mount, not a mounted single-file inode.
  const tmp = join(work, "credentials", "node.new");
  await copyFile(join(work, name + ".token"), tmp);
  await chmod(tmp, 0o600);
  await rename(tmp, join(work, "credentials", "node.token"));
}

// The trusted test driver needs the temporary admin kubeconfig, Chromium does not.
const kubeconfig = process.env.KUBECONFIG;
delete process.env.KUBECONFIG;
let browser;
try { browser = await launchChromium(chrome, pin); }
finally { process.env.KUBECONFIG = kubeconfig; }
const { evaluate, send, contains, absent, click, fillLogin, exceptions, body } = browser;
const status = (path, options = {}) => evaluate(`fetch(${JSON.stringify(path)}, ${JSON.stringify(options)}).then(r => r.status)`);
const present = async text => (await body()).includes(text);
async function inventory() {
  await contains(node.metadata.name);
  await contains(node.metadata.uid);
  await contains("project-ci");
  const data = await evaluate("fetch('/api/v1/observations').then(async r => ({status:r.status, data:await r.json()}))");
  assert.equal(data.status, 200);
  assert.equal(data.data.data_mode, "live");
  const items = data.data.items.filter(item => item.resource.kind === "Node");
  assert.equal(items.length, 1);
  const [item] = items;
  assert.equal(item.resource.name, node.metadata.name);
  assert.equal(item.resource.uid, node.metadata.uid);
  assert.ok(item.resource.resource_version);
  assert.equal(item.source, "kubernetes/core/v1/node.status");
  assert.equal(item.project_id, "project-ci");
}
async function refresh() {
  await contains("刷新观察");
  await click("刷新观察");
  await inventory();
}
async function denied() {
  // Authorization revocation can take time to propagate through the API server.
  await until(async () => (await status("/api/v1/observations")) === 502, "real upstream denial", 65_000);
  await until(async () => (await present("当前数据不可用")) || (await present("刷新观察")), "refresh or denial");
  if (!(await present("当前数据不可用"))) await click("刷新观察");
  await contains("当前数据不可用");
  await contains("诊断代码：HTTP_ERROR");
  await absent(node.metadata.name);
  await absent(node.metadata.uid);
  await absent("project-ci");
  assert.equal(await status("/api/v1/console/session"), 200);
}
async function recover(token) {
  await replaceToken(token);
  // Automatic polling may already have recovered the session.
  await until(async () => (await present("重新验证")) || (await present(node.metadata.uid)), "retry or recovery");
  if (await present("重新验证")) await click("重新验证");
  await inventory();
}
try {
  await browser.navigate(origin + "/");
  await contains("管理员登录");
  assert.equal(await evaluate("document.body.dataset.mode"), "live");
  assert.equal(await status("/api/v1/observations"), 401);
  await absent(node.metadata.name);
  await fillLogin("admin", "incorrect-fixture-password");
  await contains("登录失败");
  await fillLogin("admin", "browser-fixture-password");
  await contains("Live 会话与项目范围已验证");
  const session = (await send("Network.getAllCookies")).cookies.find(c => c.name === "__Host-ccp_session");
  assert.ok(session && session.httpOnly && session.secure && session.sameSite === "Strict");
  assert.equal(await evaluate("document.cookie"), "");
  assert.equal(await evaluate("localStorage.length + sessionStorage.length"), 0);
  await click("Clusters");
  await inventory();
  await click("GPUs");
  await contains("当前授权快照没有 GPU 扩展资源上报");
  await click("Clusters");

  // Same reviewed chart, successive Helm release revisions; no RBAC widening.
  helm("upgrade", release, chart, "--namespace", a, "--atomic", "--wait");
  history(a, 2);
  assert.equal(scope(a), identity);
  await refresh();
  await replaceToken("rotated");
  await refresh();
  helm("rollback", release, "1", "--namespace", a, "--wait");
  history(a, 3);
  assert.equal(scope(a), identity);
  await refresh();

  // A separate account has no grant. Swap without restarting the container.
  await replaceToken("denied");
  await denied();
  await recover("rotated");

  // Remove A while the same React session is live. B must survive independently.
  uninstall(a);
  await denied();
  assert.equal(scope(b), survivor);
  history(b, 1);
  await recover("ccp-reader-b");
  // Do not print cookie bytes even if continuity fails.
  assert.ok((await send("Network.getAllCookies")).cookies.some(c => c.name === session.name && c.value === session.value),
    "the original session survived the complete reader lifecycle");
  assert.equal(await status("/api/v1/console/logout", { method: "POST" }), 403);
  await click("退出登录");
  await contains("管理员登录");
  await until(async () => (await status("/api/v1/console/session")) === 401, "server-side logout");
  assert.equal(await status("/api/v1/observations"), 401);
  await absent(node.metadata.name);
  await absent(node.metadata.uid);
  await absent("project-ci");
  assert.deepEqual(exceptions, []);
  uninstall(b);
  console.log("react_reader_browser=PASS upstream=real_kind tls=leaf_pin login=verified node_identity=verified same_session=verified upgrade=verified rollback=verified rbac_denial=verified hot_token_replacement=verified survivor=verified logout=401 physical_gpu=false");
} finally {
  await browser.close();
}
