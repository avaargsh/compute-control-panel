const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");

const app = fs.readFileSync(path.join(__dirname, "../../internal/consoleui/assets/app.js"), "utf8");

class Element {
  constructor(tag) {
    this.tag = tag;
    this.children = [];
    this.classList = { add() {}, remove() {}, toggle() {} };
  }
  append(child) { this.children.push(child); }
  replaceChildren() { this.children = []; }
  setAttribute() {}
  removeAttribute() {}
  addEventListener(type, handler) { this[type] = handler; }
}
function text(element) {
  return [element.textContent, ...element.children.flatMap(text)].filter(value => value !== undefined);
}

function rows(element) {
  return [
    ...(element.tag === "tr" ? [text(element)] : []),
    ...element.children.flatMap(rows),
  ];
}

async function preview(items) {
  const ids = new Map();
  const get = (id) => {
    if (!ids.has(id)) ids.set(id, new Element());
    return ids.get(id);
  };
  const gpus = new Element();
  gpus.dataset = { page: "gpus" };
  const clusters = new Element();
  clusters.dataset = { page: "clusters" };
  // Run the actual embedded JS, including its first fetch and tab listener.
  class Clock extends Date {
    static now() { return Date.parse("2026-11-25T00:00:00Z"); }
  }
  let reads = 0;
  const context = vm.createContext({
    Date: Clock,
    document: {
      getElementById: get,
      createElement: (tag) => new Element(tag),
      querySelectorAll: () => [clusters, gpus],
      addEventListener() {},
    },
    Node: Element,
    fetch: async () => {
      reads++;
      return { ok: true, json: async () => ({ data_mode: "demo", items, generated_at: "2026-11-25T00:00:00Z" }) };
    },
    setTimeout: () => {},
    clearTimeout: () => {},
  });
  await vm.runInContext(app, context, { filename: "app.js" });
  const dashboard = text(get("view"));
  const dashboardRows = rows(get("view"));
  clusters.click();
  const clusterRows = rows(get("view"));
  gpus.click();
  return { get, selectClusters: () => clusters.click(), selectGPUs: () => gpus.click(),
    view: () => text(get("view")), rowTexts: () => rows(get("view")), readCount: () => reads,
    dashboard, dashboardRows, clusterRows, gpus: text(get("view")), gpuRows: rows(get("view")), readSnapshot: vm.runInContext("readObservationSnapshot", context), login: vm.runInContext("liveLogin", context), logout: vm.runInContext("liveLogout", context) };
}

function quantity(capacity, allocatable = capacity, name = "example.com/gpu") {
  return {
    source: "synthetic/demo",
    resource: { kind: "NodeGPUResource", name: "demo-node/" + name },
    reported_quantity: { resource_name: name, capacity, allocatable },
    status: "UNKNOWN",
    observed_at: "2026-11-24T23:59:59Z",
    expires_at: "2026-11-25T00:01:00Z",
  };
}

function metric(page, title) {
  const label = page.indexOf(title);
  assert.notEqual(label, -1, `missing metric: ${title}`);
  return page[label + 1];
}

test("missing GPU reports are distinguishable from explicitly reported zero", async () => {
  const absent = await preview([]);
  assert.equal(metric(absent.dashboard, "GPU 资源上报容量"), "未上报");
  assert.equal(metric(absent.gpus, "Node 上报 Capacity"), "未上报");
  assert.equal(metric(absent.gpus, "Node 上报 Allocatable"), "未上报");
  const zero = await preview([quantity("0")]);
  assert.equal(metric(zero.dashboard, "GPU 资源上报容量"), "0");
  assert.equal(metric(zero.gpus, "Node 上报 Allocatable"), "0");
});

test("an incomplete GPU report never becomes a misleading partial total", async () => {
  const result = await preview([quantity("4", "3"), quantity("bad", "2")]);
  assert.equal(metric(result.dashboard, "GPU 资源上报容量"), "数据不完整");
  assert.equal(metric(result.gpus, "Node 上报 Capacity"), "数据不完整");
  assert.equal(metric(result.gpus, "Node 上报 Allocatable"), "5");
  assert.equal(result.gpus.includes("bad"), false);
});

test("reported GPU quantities are summed without rounding", async () => {
  const result = await preview([quantity("9007199254740993"), quantity("2", "0")]);
  assert.equal(metric(result.dashboard, "GPU 资源上报容量"), "9007199254740995");
  assert.equal(metric(result.gpus, "Node 上报 Allocatable"), "9007199254740993");
});

test("heterogeneous whole GPUs and accelerator slices are never summed together", async () => {
  const result = await preview([
    quantity("4", "3", "nvidia.com/gpu"),
    quantity("2", "1", "nvidia.com/gpu"),
    quantity("8", "4", "nvidia.com/mig-1g.10gb"),
    quantity("8", "6", "huawei.com/Ascend910"),
  ]);
  assert.equal(metric(result.dashboard, "GPU 资源上报容量"), "按资源名查看");
  assert.equal(metric(result.gpus, "GPU 扩展资源类型"), "3");
  assert.equal(metric(result.gpus, "Node 上报 Capacity"), "按资源名查看");
  assert.equal(metric(result.gpus, "Node 上报 Allocatable"), "按资源名查看");
  for (const expected of [
    ["huawei.com/Ascend910", "1", "8", "6"],
    ["nvidia.com/gpu", "2", "6", "4"],
    ["nvidia.com/mig-1g.10gb", "1", "8", "4"],
  ]) {
    for (const rows of [result.dashboardRows, result.gpuRows]) {
      assert.ok(rows.some(row => JSON.stringify(row) === JSON.stringify(expected)), expected.join(" "));
    }
  }
});

test("an unknown resource name cannot contribute to any aggregate", async () => {
  const result = await preview([quantity("4", "3"), quantity("8", "6", "")]);
  assert.equal(metric(result.dashboard, "GPU 资源上报容量"), "数据不完整");
  assert.equal(metric(result.gpus, "GPU 扩展资源类型"), "数据不完整");
  assert.equal(metric(result.gpus, "Node 上报 Capacity"), "数据不完整");
  assert.ok(result.gpuRows.some(row => row[0] === "example.com/gpu" && row[2] === "4"));
  assert.ok(result.gpuRows.some(row => row[0] === "资源名缺失或无效" && row[2] === "数据不完整"));
});

test("expired or invalid-time records prevent a misleading current total", async () => {
  const expired = { ...quantity("8"), expires_at: "2026-11-25T00:00:00Z" };
  const stale = await preview([quantity("4"), expired]);
  assert.equal(metric(stale.dashboard, "GPU 资源上报容量"), "观察过期");
  assert.equal(metric(stale.gpus, "Node 上报 Allocatable"), "观察过期");
  assert.ok(stale.gpus.includes("观察过期"));
  const mixed = await preview([quantity("4"), { ...expired, reported_quantity: {
    ...expired.reported_quantity, resource_name: "nvidia.com/mig-1g.10gb",
  }}]);
  assert.equal(metric(mixed.dashboard, "GPU 资源上报容量"), "按资源名查看");
  assert.ok(mixed.dashboardRows.some(row => row[0] === "nvidia.com/mig-1g.10gb" && row[2] === "观察过期"));
  for (const record of [
    { ...quantity("8"), observed_at: "2026-11-25T00:00:10Z" },
    { ...quantity("8"), expires_at: "bad" },
    { ...quantity("8"), observed_at: "2026-11-25T00:01:00Z" },
  ]) {
    const result = await preview([quantity("4"), record]);
    assert.equal(metric(result.dashboard, "GPU 资源上报容量"), "时间未验证");
    assert.equal(metric(result.gpus, "Node 上报 Allocatable"), "时间未验证");
  }
});

test("a fresh GPU counter cannot display an available physical-device status", async () => {
  const result = await preview([{ ...quantity("4"), status: "AVAILABLE" }]);
  assert.equal(metric(result.gpus, "Node 上报 Capacity"), "4");
  assert.ok(result.gpus.includes("未验证"));
  assert.equal(result.gpus.includes("正常"), false);
});

function nodeRecord(uid, status = "DEGRADED", reason_code = "NODE_UNSCHEDULABLE") {
  return {
    source: "synthetic/demo", source_revision: "fixture-v42", project_id: "project-a",
    resource: { kind: "Node", name: "worker-a", cluster_id: "cluster-a", uid, resource_version: "42" },
    status, reason_code,
    observed_at: "2026-11-24T23:59:59.123456789Z",
    expires_at: "2026-11-25T00:01:00Z",
  };
}

test("same-name nodes retain their independent UID and revision in visible evidence", async () => {
  const result = await preview([
    nodeRecord("uid-before"),
    { ...nodeRecord("uid-after"), resource: { ...nodeRecord("uid-after").resource,
      cluster_id: "cluster-b", resource_version: "43" }, source_revision: "fixture-v43" },
  ]);
  const first = result.clusterRows.find(row => row.includes("uid-before"));
  const second = result.clusterRows.find(row => row.includes("uid-after"));
  assert.ok(first, "first UID visible");
  assert.ok(second, "second UID visible");
  assert.ok(first.includes("cluster-a") && first.includes("42") && first.includes("fixture-v42"));
  assert.ok(second.includes("cluster-b") && second.includes("43") && second.includes("fixture-v43"));
  assert.ok(first.includes("synthetic/demo") && first.includes("project-a"));
  assert.ok(first.includes("2026-11-24T23:59:59.123456789Z") && first.includes("2026-11-25T00:01:00Z"));
  assert.ok(first.includes("NODE_UNSCHEDULABLE") && first.includes("节点已标记不可调度；检查维护计划。"));
  assert.ok(!first.includes("uid-after") && !second.includes("uid-before"));
});

test("GPU evidence uses only the owning node UID; never a physical-device UID or a guessed name", async () => {
  const reported = { ...quantity("4", "3"), resource: { kind: "NodeGPUResource", name: "worker-a/example.com/gpu",
    cluster_id: "cluster-a", node_uid: "node-owner", uid: "must-not-display-device-uid", resource_version: "44" },
    source_revision: "fixture-v44", project_id: "project-a" };
  const unreported = { ...quantity("2", "1"), resource: { kind: "NodeGPUResource", name: "worker-a/example.com/gpu",
    cluster_id: "cluster-b", uid: "must-not-guess-node-uid" } };
  const result = await preview([nodeRecord("uid-before"), reported, unreported]);
  const a = result.gpuRows.find(row => row.includes("node-owner"));
  const b = result.gpuRows.find(row => row.includes("cluster-b"));
  assert.ok(a && a.includes("所属 Node UID（非设备 UID）") && a.includes("44") && a.includes("fixture-v44"));
  assert.ok(b && b.includes("所属 Node UID（非设备 UID）") && b.includes("未上报"));
  assert.ok(!result.gpus.includes("uid-before") && !result.gpus.includes("must-not-display-device-uid") &&
    !result.gpus.includes("must-not-guess-node-uid"));
});

test("diagnostics do not confuse stale observations with the original source reason", async () => {
  const stale = { ...nodeRecord("uid-stale"), expires_at: "2026-11-25T00:00:00Z" };
  const invalid = { ...nodeRecord("uid-invalid"), expires_at: "not-a-time" };
  const unknown = nodeRecord("uid-unknown", "UNKNOWN", "UNRECOGNIZED_FIXTURE_CODE");
  const result = await preview([stale, invalid, unknown]);
  const byUID = uid => result.clusterRows.find(row => row.includes(uid));
  assert.ok(byUID("uid-stale").includes("观察已过期；刷新以获取最新状态。"));
  assert.ok(byUID("uid-stale").includes("NODE_UNSCHEDULABLE"), "source reason retained separately");
  assert.ok(byUID("uid-invalid").includes("观察时间未验证；检查时钟与来源。"));
  assert.ok(byUID("uid-invalid").includes("无有效时间"));
  assert.ok(byUID("uid-unknown").includes("UNRECOGNIZED_FIXTURE_CODE"));
  assert.ok(byUID("uid-unknown").includes("来源返回未识别的诊断码；请检查源记录。"));
});

function query(ui, value) {
  ui.get("record-query").value = value;
  ui.get("record-query").input();
}

function statusFilter(ui, value) {
  ui.get("record-status").value = value;
  ui.get("record-status").change();
}

test("large node lists paginate and filter the raw details without changing authorized totals", async () => {
  const items = Array.from({ length: 120 }, (_, i) => ({
    ...nodeRecord("uid-" + i, i % 2 ? "DEGRADED" : "AVAILABLE", i % 2 ? "NODE_UNSCHEDULABLE" : ""),
    resource: { ...nodeRecord("uid-" + i).resource, name: "worker-" + i, cluster_id: i < 60 ? "cluster-a" : "cluster-b" },
  }));
  const ui = await preview(items);
  assert.equal(ui.dashboardRows.filter(row => row.includes("Node UID")).length, 50);
  assert.equal(metric(ui.dashboard, "节点上报数量"), "120");
  assert.ok(ui.dashboard.some(value => typeof value === "string" && value.includes("显示前 50 / 120 条")));
  ui.selectClusters();
  const visible = () => ui.rowTexts().filter(row => row.includes("Node UID"));
  assert.equal(visible().length, 50);
  assert.equal(ui.get("record-count").textContent, "匹配 120 / 120 · 显示 1–50");
  assert.equal(metric(ui.view(), "节点总量"), "120");
  assert.equal(ui.get("record-prev").disabled, true);
  ui.get("record-next").click();
  assert.equal(visible().length, 50);
  assert.ok(visible().some(row => row.includes("worker-50")));
  ui.get("record-next").click();
  assert.equal(visible().length, 20);
  assert.equal(ui.get("record-next").disabled, true);
  assert.equal(ui.get("record-count").textContent, "匹配 120 / 120 · 显示 101–120");
  query(ui, "  UID-119  ");
  assert.equal(visible().length, 1);
  assert.ok(visible()[0].includes("worker-119"));
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 120 · 显示 1–1");
  assert.equal(metric(ui.view(), "节点总量"), "120");
  assert.equal(metric(ui.view(), "Ready 节点"), "60");
  statusFilter(ui, "AVAILABLE");
  assert.equal(visible().length, 0);
  assert.ok(ui.view().includes("没有符合筛选条件的记录"));
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 120");
  ui.get("record-reset").click();
  assert.equal(visible().length, 50);
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.get("record-status").value, "ALL");
  query(ui, "cluster-b");
  statusFilter(ui, "DEGRADED");
  assert.equal(visible().length, 30);
  assert.equal(ui.readCount(), 1, "filtering and pagination are local only");
});

test("GPU filters do not change per-resource summaries or search a hidden device UID", async () => {
  const records = [
    { ...quantity("4", "3", "nvidia.com/gpu"), resource: { kind: "NodeGPUResource",
      name: "worker-a/nvidia.com/gpu", cluster_id: "cluster-a", node_uid: "node-owner-a", uid: "hidden-device-a" } },
    { ...quantity("8", "6", "nvidia.com/mig-1g.10gb"), resource: { kind: "NodeGPUResource",
      name: "worker-b/nvidia.com/mig-1g.10gb", cluster_id: "cluster-b", node_uid: "node-owner-b" } },
  ];
  const ui = await preview([nodeRecord("node-owner-a"), ...records]);
  const visible = () => ui.rowTexts().filter(row => row.includes("所属 Node UID（非设备 UID）"));
  query(ui, "MIG");
  assert.equal(visible().length, 1);
  assert.ok(visible()[0].includes("worker-b"));
  assert.equal(metric(ui.view(), "GPU 扩展资源类型"), "2");
  assert.ok(ui.rowTexts().some(row => JSON.stringify(row) === JSON.stringify(["nvidia.com/gpu","1","4","3"])));
  query(ui, "hidden-device-a");
  assert.equal(visible().length, 0);
  query(ui, "node-owner-a");
  assert.equal(visible().length, 1);
  ui.selectClusters();
  assert.equal(ui.get("record-query").value, "");
  query(ui, "worker-a");
  ui.selectGPUs();
  assert.equal(ui.get("record-query").value, "node-owner-a");
  assert.equal(visible().length, 1);
  assert.equal(ui.readCount(), 1);
});

async function transitions({ observedIn = 0, includeGPU = false } = {}) {
  let now = Date.parse("2026-11-25T00:00:00Z");
  let result = "success";
  let reads = 0;
  const timers = new Map();
  let nextTimer = 0;
  const ids = new Map();
  const get = (id) => {
    if (!ids.has(id)) ids.set(id, new Element());
    return ids.get(id);
  };
  const events = new Element();
  const clusters = new Element();
  clusters.dataset = { page: "clusters" };
  const gpus = new Element();
  gpus.dataset = { page: "gpus" };
  class Clock extends Date {
    static now() { return now; }
  }

  await vm.runInNewContext(app, {
    Date: Clock,
    Node: Element,
    document: {
      getElementById: get,
      createElement: () => new Element(),
      querySelectorAll: () => [clusters, gpus],
      addEventListener: events.addEventListener.bind(events),
      visibilityState: "visible",
    },
    fetch: async () => {
      reads++;
      if (result === "failure") return { ok: false };
      return {
        ok: true,
        json: async () => ({
          data_mode: "demo",
          generated_at: new Date(now).toISOString(),
          items: [{
            source: "synthetic/demo",
            status: "AVAILABLE",
            observed_at: new Date(now + observedIn).toISOString(),
            expires_at: new Date(now + 1000).toISOString(),
            resource: { kind: "Node", name: "fixture-node" },
          }, ...(includeGPU ? [{
            ...quantity("4", "3"),
            observed_at: new Date(now).toISOString(),
            expires_at: new Date(now + 1000).toISOString(),
          }] : [])],
        }),
      };
    },
    setInterval: () => {},
    setTimeout: (fn, ms) => { timers.set(++nextTimer, { fn, time: now + ms }); return nextTimer; },
    clearTimeout: (id) => { timers.delete(id); },
  }, { filename: "app.js" });

  clusters.click();
  return {
    get,
    view: () => text(get("view")),
    showGPUs: () => gpus.click(),
    readCount: () => reads,
    timers: () => timers.size,
    advance: (ms, run = true) => {
      now += ms;
      if (!run) return;
      for (const [id, timer] of [...timers]) {
        if (timer.time <= now) {
          timers.delete(id);
          timer.fn();
        }
      }
    },
    resume: () => events.visibilitychange?.(),
    refresh: async (next) => { result = next; await get("refresh").click(); },
  };
}

test("healthy observation becomes stale at its expiry without an HTTP request", async () => {
  const ui = await transitions();
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  ui.advance(999);
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  ui.advance(1);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  assert.equal(ui.view().includes("观察过期"), true);
  assert.equal(ui.view().includes("观察已过期；刷新以获取最新状态。"), true);
  assert.equal(ui.readCount(), 1);
});

test("status filtering re-evaluates local expiry and resets on failed read", async () => {
  const ui = await transitions();
  statusFilter(ui, "STALE");
  assert.equal(ui.view().includes("fixture-node"), false);
  ui.advance(1000);
  assert.equal(ui.view().includes("fixture-node"), true);
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  assert.equal(ui.readCount(), 1);
  query(ui, "fixture-node");
  await ui.refresh("failure");
  assert.equal(ui.get("record-filter").hidden, true);
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.get("record-status").value, "ALL");
  await ui.refresh("success");
  assert.equal(ui.view().includes("fixture-node"), true);
  assert.equal(ui.get("record-query").value, "");
});

test("GPU summary expires automatically without a new request", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.showGPUs();
  assert.equal(metric(ui.view(), "Node 上报 Capacity"), "4");
  ui.advance(999);
  assert.equal(metric(ui.view(), "Node 上报 Capacity"), "4");
  ui.advance(1);
  assert.equal(metric(ui.view(), "Node 上报 Capacity"), "观察过期");
  assert.equal(ui.readCount(), 1);
});

test("a future observation stays unknown until its start time", async () => {
  const ui = await transitions({ observedIn: 500 });
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  ui.advance(499);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  ui.advance(1);
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  ui.advance(500);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  assert.equal(ui.readCount(), 1);
});

test("restoring a tab rechecks expiry even if timers were throttled", async () => {
  const ui = await transitions();
  ui.advance(1001, false);
  ui.resume();
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  assert.equal(ui.readCount(), 1);
});

test("a failed read clears previous data, and only a fresh success restores it", async () => {
  const ui = await transitions();
  await ui.refresh("failure");
  assert.equal(ui.view().includes("fixture-node"), false);
  assert.equal(ui.timers(), 0);
  await ui.refresh("success");
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  ui.advance(1000);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
});

// Test the exact helper loaded with the existing embedded renderer.
test("explicit observation mode and live session fences never fall back", async () => {
  const { readSnapshot } = await preview([]);
  const session = { authenticated: true, project_id: "project-a", csrf_token: "session-a" };
  const live = { data_mode: "live", items: [{ source: "kubernetes/core/v1/node.status", project_id: "project-a" }] };
  const demo = { data_mode: "demo", items: [{ source: "synthetic/demo" }] };
  const cases = [
    ["demo only", "demo", [demo], true, 1],
    ["live scoped", "live", [session, live, session], true, 3],
    ["live rejects demo", "live", [session, demo], false, 2],
    ["demo rejects live", "demo", [live], false, 1],
    ["foreign project", "live", [session, { ...live, items: [{ ...live.items[0], project_id: "other" }] }], false, 2],
    ["synthetic live source", "live", [session, { ...live, items: demo.items }], false, 2],
    ["anonymous denied", "live", [null], false, 1],
    ["upstream failed", "live", [session, null], false, 2],
    ["logout mid-read", "live", [session, live, null], false, 3],
    ["project changed", "live", [session, live, { ...session, project_id: "other" }], false, 3],
    ["same project session replaced", "live", [session, live, { ...session, csrf_token: "session-b" }], false, 3],
    ["missing session fence", "live", [{ authenticated: true, project_id: "project-a" }], false, 1],
    ["invalid mode", "unknown", [], false, 0],
    ["null item", "demo", [{ data_mode: "demo", items: [null] }], false, 1],
  ];
  for (const [name, mode, replies, ok, count] of cases) {
    const paths = [];
    const fetcher = async (path, options) => {
      paths.push(path);
      assert.equal(options.cache, "no-store");
      assert.equal(options.credentials, "same-origin");
      assert.equal(options.redirect, "error");
      const reply = replies[paths.length - 1];
      return { ok: reply != null, json: async () => reply };
    };
    if (ok) {
      const payload = await readSnapshot(mode, fetcher);
      assert.equal(payload, replies[mode === "live" ? 1 : 0], name);
    } else {
      await assert.rejects(readSnapshot(mode, fetcher), undefined, name);
    }
    const expected = mode === "live"
      ? ["/api/v1/console/session", "/api/v1/observations", "/api/v1/console/session"]
      : ["/api/v1/observations"];
    assert.deepEqual(paths, expected.slice(0, count), name);
  }
});

test("live login and logout reuse same-origin endpoints and reject unverified responses", async () => {
  const { login, logout } = await preview([]);
  const calls = [];
  const fetcher = async (path, options) => {
    calls.push([path, options]);
    assert.equal(options.cache, "no-store");
    assert.equal(options.credentials, "same-origin");
    assert.equal(options.redirect, "error");
    return { ok: true, status: path.endsWith("/logout") ? 204 : 200,
      json: async () => ({ authenticated: true, csrf_token: "fixture-token" }) };
  };
  await login("fixture-admin", "fixture-password", fetcher);
  await logout(fetcher);
  assert.deepEqual(calls.map(([p]) => p), ["/api/v1/console/login", "/api/v1/console/session", "/api/v1/console/logout"]);
  assert.equal(calls[0][1].method, "POST");
  assert.deepEqual(JSON.parse(calls[0][1].body), { username: "fixture-admin", password: "fixture-password" });
  assert.equal(calls[2][1].headers["X-CCP-CSRF"], "fixture-token");
  await assert.rejects(login("a", "b", async () => ({ ok: false })));
  await assert.rejects(logout(async () => ({ ok: true, json: async () => ({ authenticated: true }) })));
});


async function liveLifecycle(load) {
  const ids = new Map();
  const get = (id) => {
    if (!ids.has(id)) ids.set(id, new Element());
    return ids.get(id);
  };
  const clusters = new Element();
  clusters.dataset = { page: "clusters" };
  const doc = new Element();
  Object.assign(doc, { body: { dataset: { mode: "live" } }, visibilityState: "visible",
    getElementById: get, createElement: () => new Element(), querySelectorAll: () => [clusters] });
  const win = new Element();
  const session = { authenticated: true, project_id: "project-a", csrf_token: "fixture-session" };
  const record = (name) => ({
    data_mode: "live", generated_at: new Date().toISOString(), items: [{
      source: "kubernetes/core/v1/node.status", project_id: "project-a", status: "AVAILABLE",
      observed_at: new Date(Date.now()-1000).toISOString(), expires_at: new Date(Date.now()+60000).toISOString(),
      resource: { kind: "Node", name, cluster_id: "cluster-a" },
    }],
  });
  let resolveRead, reads = 0, authenticated = true, failLogout = false, interval;
  const gate = new Promise(resolve => { resolveRead = resolve; });
  const fetcher = async (path) => {
    if (path.endsWith("/session")) return { ok: authenticated, json: async () => session };
    if (path.endsWith("/login")) {
      authenticated = true;
      return { ok: true, json: async () => ({ authenticated: true }) };
    }
    if (path.endsWith("/logout")) {
      if (failLogout) return { ok: false };
      authenticated = false;
      return { ok: true, status: 204 };
    }
    if (path.endsWith("/observations")) {
      const n = ++reads;
      if (n === 2) await gate;
      return { ok: true, json: async () => record(n === 2 ? "invalidated-node" : "current-node") };
    }
    throw new Error("unexpected path");
  };
  const ready = load({ document: doc, window: win, Node: Element, fetch: fetcher,
    setTimeout: () => 1, clearTimeout: () => {}, setInterval: fn => { interval = fn; } });
  await ready;
  return { get, doc, win, selectClusters: () => clusters.click(), reads: () => reads, resolveRead, tick: () => interval(),
    failLogout: () => { failLogout = true; },
    view: () => text(get("view")),
    hide: () => { doc.visibilityState = "hidden"; doc.visibilitychange(); },
    show: () => { doc.visibilityState = "visible"; doc.visibilitychange(); } };
}

test("Live returns from a hidden page with an in-flight read: discard old results and revalidate immediately", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  assert.equal(ui.view().includes("current-node"), true);
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  ui.hide();
  assert.equal(ui.view().includes("current-node"), false);
  ui.show();
  ui.resolveRead();
  await pending;
  assert.equal(ui.reads(), 3);
  assert.equal(ui.view().includes("invalidated-node"), false);
  assert.equal(ui.view().includes("current-node"), true);
  await ui.get("logout").click();
  const reads = ui.reads();
  ui.hide();
  ui.show();
  ui.tick();
  assert.equal(ui.reads(), reads);
  assert.equal(ui.view().includes("current-node"), false);
});

test("Live filter stays during a normal refresh, but logout and hidden-page transitions clear it", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.selectClusters();
  query(ui, "current-node");
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  assert.equal(ui.get("record-query").value, "current-node");
  assert.equal(ui.get("record-count").textContent, "正在读取…");
  assert.ok(!ui.view().includes("current-node"));
  ui.resolveRead();
  await pending;
  assert.equal(ui.get("record-query").value, "current-node");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 1");
  ui.hide();
  assert.equal(ui.get("record-filter").hidden, true);
  assert.equal(ui.get("record-query").value, "");
  ui.show();
  for (let i = 0; i < 32 && ui.get("record-count").textContent !== "匹配 1 / 1 · 显示 1–1"; i++) await Promise.resolve();
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  query(ui, "current-node");
  await ui.get("logout").click();
  assert.equal(ui.get("record-filter").hidden, true);
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.view().includes("current-node"), false);
});
