const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");
const { createHash } = require("node:crypto");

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
  focus() {}
  addEventListener(type, handler) { this[type] = handler; }
}
function findViewButton(element, label, id) {
  function findAction(item) {
    if ((id ? item.id === id : item.textContent === label) && typeof item.click === "function") return item;
    for (const child of item.children) {
      const found = findAction(child);
      if (found) return found;
    }
  }
  const button = findAction(element);
  assert.ok(button, "missing action: " + label);
  return button;
}
function clickViewButton(element, label) { return findViewButton(element, label).click(); }
function text(element) {
  return [element.textContent, ...element.children.flatMap(text)].filter(value => value !== undefined);
}

function rows(element) {
  return [
    ...(element.tag === "tr" ? [element.children.flatMap(cell =>
      cell.children.some(child => child.className === "compact-label")
        ? cell.children.filter(child => child.className !== "compact-label").flatMap(text)
        : text(cell))] : []),
    ...element.children.flatMap(rows),
  ];
}

async function preview(items) {
  const ids = new Map();
  const get = (id) => {
    if (!ids.has(id)) ids.set(id, new Element());
    return ids.get(id);
  };
  const dashboardNav = new Element();
  dashboardNav.dataset = { page: "dashboard" };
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
    Date: Clock, AbortSignal,
    document: {
      getElementById: get,
      createElement: (tag) => new Element(tag),
      querySelectorAll: () => [dashboardNav, clusters, gpus],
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
  return { get, selectDashboard: () => dashboardNav.click(), selectClusters: () => clusters.click(), selectGPUs: () => gpus.click(),
    click: (label) => clickViewButton(get("view"), label),
    emptyAction: name => findViewButton(get("view"), name, "record-empty-" + name),
    bottomAction: direction => findViewButton(get("view"), direction, "record-bottom-" + direction),
    attentionAction: status => findViewButton(get("view"), status, "node-attention-" + status),
    groupAction: name => findViewButton(get("view"), "查看明细", "gpu-group-" + (name === null ? "!invalid" : encodeURIComponent(name))),
    replaceItems: async (next) => { items = next; await get("refresh").click(); },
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

test("contradictory GPU counters cannot contribute a numeric aggregate", async () => {
  const conflict = quantity("2", "3");
  const valid = quantity("8", "4");
  for (const records of [[valid, conflict], [conflict, valid]]) {
    const ui = await preview(records);
    assert.equal(metric(ui.dashboard, "GPU 资源上报容量"), "数据冲突");
    assert.equal(metric(ui.gpus, "Node 上报 Capacity"), "数据冲突");
    assert.equal(metric(ui.gpus, "Node 上报 Allocatable"), "数据冲突");
    for (const reportRows of [ui.dashboardRows, ui.gpuRows]) {
      assert.ok(reportRows.some(row => row.join("|") === "example.com/gpu|2|数据冲突|数据冲突|查看明细"));
    }
    assert.ok(ui.gpuRows.some(row => row.includes("2") && row.includes("3") &&
      row.includes("不可比较（Allocatable 大于 Capacity）")), "raw conflicting values stay visible for diagnosis");
  }
  const heterogeneous = await preview([conflict, quantity("4", "3", "example.com/slice")]);
  assert.equal(metric(heterogeneous.dashboard, "GPU 资源上报容量"), "按资源名查看");
  assert.ok(heterogeneous.dashboardRows.some(row => row.join("|") === "example.com/slice|1|4|3|查看明细"));
});

test("a malformed observation response clears previous data instead of showing a false success", async () => {
  const good = quantity("4", "3");
  const ui = await preview([good]);
  for (const malformed of [
    { source: "synthetic/demo" },
    { ...good, resource: { kind: "NodeGPUResource", name: { invalid: true } } },
    { ...good, resource: { kind: "Unsupported", name: "node" } },
    { ...good, observed_at: { toString: "invalid" } },
  ]) {
    await ui.replaceItems([malformed]);
    assert.equal(ui.get("connection").textContent, "Demo 数据无法读取");
    assert.ok(!ui.view().includes("Node 上报 Capacity"));
    await ui.replaceItems([good]);
    assert.equal(metric(ui.view(), "Node 上报 Capacity"), "4");
  }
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
    ["huawei.com/Ascend910", "1", "8", "6", "查看明细"],
    ["nvidia.com/gpu", "2", "6", "4", "查看明细"],
    ["nvidia.com/mig-1g.10gb", "1", "8", "4", "查看明细"],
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
  assert.ok(result.gpus.includes("观察有效"));
  assert.ok(result.gpus.includes("物理设备状态"));
  assert.ok(result.gpus.includes("未验证"));
  assert.equal(result.gpus.includes("正常"), false);
});

test("GPU freshness selector distinguishes current, expired and unverified timestamps without implying device health", async () => {
  const ui = await preview([
    nodeRecord("ready", "AVAILABLE", ""),
    {...quantity("4", "3", "example.com/current"), status: "AVAILABLE"},
    {...quantity("6", "5", "example.com/expired"), expires_at: "2026-11-25T00:00:00Z"},
    {...quantity("7", "6", "example.com/future"), observed_at: "2026-11-25T00:00:10Z"},
    {...quantity("8", "7", "example.com/invalid"), expires_at: "invalid"},
  ]);
  const options = () => ui.get("record-status").children.map(option => option.value);
  const records = () => ui.rowTexts().filter(row => row.includes("物理设备状态"));
  assert.deepEqual(options(), ["ALL", "CURRENT", "UNKNOWN", "STALE"]);
  assert.equal(ui.get("record-status-label").textContent, "观察新鲜度");
  assert.equal(records().length, 4);
  for (const row of records()) {
    assert.ok(row.includes("未验证"));
    assert.ok(!row.includes("正常"));
  }
  for (const [value, label, count] of [["CURRENT", "观察有效", 1], ["UNKNOWN", "时间未验证", 2], ["STALE", "观察过期", 1]]) {
    statusFilter(ui, value);
    assert.equal(ui.get("record-count").textContent, `匹配 ${count} / 4 · 显示 1–${count}`);
    assert.equal(records().length, count);
    assert.ok(records().every(row => row.includes(label)));
  }
  // A Node-only status cannot widen the GPU filter.
  statusFilter(ui, "AVAILABLE");
  assert.equal(ui.get("record-status").value, "STALE");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 4 · 显示 1–1");
  ui.selectClusters();
  assert.deepEqual(options(), ["ALL", "ATTENTION", "AVAILABLE", "DEGRADED", "UNAVAILABLE", "UNKNOWN", "STALE"]);
  assert.equal(ui.get("record-status-label").textContent, "状态筛选");
  statusFilter(ui, "AVAILABLE");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  ui.selectGPUs();
  assert.equal(ui.get("record-status").value, "STALE");
  assert.equal(ui.readCount(), 1);
});

test("GPU quantity comparison counts records, not devices, and refuses invalid or expired evidence", async () => {
  const records = [
    quantity("9007199254740993", "9007199254740991", "example.com/gpu"),
    quantity("0", "0", "example.com/slice"),
    quantity("8", "9"),
    quantity("bad", "2"),
    quantity("4", "3", "invalid"),
    { ...quantity("4", "1"), expires_at: "2026-11-24T23:59:59.500Z" },
    { ...quantity("4", "1"), observed_at: "2026-11-25T00:00:10Z" },
  ];
  const ui = await preview(records);
  assert.ok(ui.view().includes("差异 1 · 相等 1 · 不可比较 5"));
  assert.ok(ui.view().includes("不是 GPU 占用、空闲或故障数量。"));
  assert.ok(ui.rowTexts().some(row => row.includes("Allocatable 比 Capacity 少 2（上报单位）")));
  for (const reason of ["Allocatable 大于 Capacity", "上报数量缺失或无效", "资源名缺失或无效", "观察已过期", "观察时间未验证"]) {
    assert.ok(ui.rowTexts().some(row => row.includes("不可比较（" + reason + "）")), reason);
  }
  query(ui, "no-match");
  ui.click("查看差异记录");
  assert.equal(ui.get("record-comparison").value, "LOWER");
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 7 · 显示 1–1");
  assert.equal(ui.readCount(), 1);
  resourceFilter(ui, "example.com/slice");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 7");
  ui.click("查看不可比较记录");
  assert.equal(ui.get("record-comparison").value, "UNVERIFIED");
  assert.equal(ui.get("record-count").textContent, "匹配 5 / 7 · 显示 1–5");
  assert.ok(ui.view().includes("差异 1 · 相等 1 · 不可比较 5"), "summary is not filtered");
  ui.get("record-reset").click();
  assert.equal(ui.get("record-comparison").value, "ALL");
  assert.equal(ui.get("record-count").textContent, "匹配 7 / 7 · 显示 1–7");
  ui.selectClusters();
  assert.equal(ui.get("record-comparison-field").hidden, true);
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

test("Node status and diagnostic precede source identity in both lists and details", async () => {
  const item = nodeRecord("uid-priority");
  const ui = await preview([item, linkedQuantity(item)]);
  for (const records of [ui.dashboardRows, ui.clusterRows]) {
    const row = records.find(r => r.includes("uid-priority"));
    assert.ok(row);
    assert.ok(row.indexOf("需关注") < row.indexOf("NODE_UNSCHEDULABLE"));
    assert.ok(row.indexOf("NODE_UNSCHEDULABLE") < row.indexOf("uid-priority"));
    assert.ok(row.includes("fixture-v42") && row.includes("2026-11-25T00:01:00Z"));
  }
  ui.selectClusters();
  ui.click("worker-a");
  const detail = ui.view();
  assert.ok(detail.indexOf("NODE_UNSCHEDULABLE") < detail.indexOf("uid-priority"));
  assert.ok(detail.includes("example.com/gpu") && detail.includes("观察有效"));
  assert.equal(ui.readCount(), 1);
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

function resourceFilter(ui, value) {
  ui.get("record-resource").value = value;
  ui.get("record-resource").change();
}

function resourceOptions(ui) {
  return ui.get("record-resource").children.map(option => option.value);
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
  assert.equal(ui.bottomAction("prev").disabled, true);
  assert.equal(ui.bottomAction("next").disabled, false);
  assert.ok(ui.view().includes("匹配 120 / 120 · 显示 1–50"));
  ui.bottomAction("next").click();
  assert.equal(visible().length, 50);
  assert.ok(visible().some(row => row.includes("worker-50")));
  assert.equal(ui.get("record-count").textContent, "匹配 120 / 120 · 显示 51–100");
  assert.equal(ui.bottomAction("prev").disabled, false);
  assert.ok(ui.view().includes("匹配 120 / 120 · 显示 51–100"));
  ui.get("record-next").click();
  assert.equal(visible().length, 20);
  assert.equal(ui.get("record-next").disabled, true);
  assert.equal(ui.bottomAction("next").disabled, true);
  assert.equal(ui.get("record-count").textContent, "匹配 120 / 120 · 显示 101–120");
  ui.bottomAction("next").click();  // mocked DOM cannot suppress a disabled click
  assert.equal(ui.get("record-count").textContent, "匹配 120 / 120 · 显示 101–120");
  ui.bottomAction("prev").click();
  assert.equal(ui.get("record-count").textContent, "匹配 120 / 120 · 显示 51–100");
  query(ui, "  UID-119  ");
  assert.equal(visible().length, 1);
  assert.ok(visible()[0].includes("worker-119"));
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 120 · 显示 1–1");
  assert.ok(!ui.view().includes("上一页") && !ui.view().includes("下一页"));
  assert.equal(metric(ui.view(), "节点总量"), "120");
  assert.equal(metric(ui.view(), "Ready 节点"), "60");
  statusFilter(ui, "AVAILABLE");
  assert.equal(visible().length, 0);
  assert.ok(ui.view().includes("没有符合筛选条件的记录"));
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 120");
  ui.emptyAction("reset").click();
  assert.equal(visible().length, 50);
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.get("record-status").value, "ALL");
  query(ui, "cluster-b");
  statusFilter(ui, "DEGRADED");
  assert.equal(visible().length, 30);
  assert.equal(ui.readCount(), 1, "filtering and pagination are local only");
});

test("empty filter results restore all records locally and stale reset cannot widen a new snapshot", async () => {
  const items = [quantity("4", "3", "nvidia.com/gpu"), quantity("8", "6", "example.com/slice")];
  const ui = await preview(items);
  resourceFilter(ui, "nvidia.com/gpu");
  statusFilter(ui, "STALE");
  query(ui, "not-found");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 2");
  const stale = ui.emptyAction("reset");
  stale.click();
  assert.equal(ui.get("record-count").textContent, "匹配 2 / 2 · 显示 1–2");
  assert.deepEqual([ui.get("record-resource").value, ui.get("record-status").value, ui.get("record-query").value], ["", "ALL", ""]);
  assert.equal(ui.readCount(), 1);
  await ui.replaceItems(items.slice(1));
  query(ui, "no-match");
  stale.click();
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 1");
  assert.equal(ui.readCount(), 2);
});

test("verified empty snapshots explain absent reports without clearing filters or claiming zero devices", async () => {
  const ui = await preview([]);
  assert.ok(ui.dashboard.includes("本次快照没有节点上报"));
  assert.ok(ui.view().includes("本次快照没有 GPU 资源上报"));
  assert.ok(ui.view().some(value => value.includes("未上报不代表物理 GPU 为零")));
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 0");
  assert.ok(!ui.view().includes("清除筛选"));
  await ui.emptyAction("refresh").click();
  assert.equal(ui.readCount(), 2);
  ui.selectClusters();
  assert.ok(ui.view().includes("本次快照没有节点上报"));
  const stale = ui.emptyAction("refresh");
  await ui.replaceItems([nodeRecord("new-node")]);
  stale.click();
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  assert.equal(ui.readCount(), 3);
});

test("GPU bottom pagination follows exact filters and rejects an action from a replaced snapshot", async () => {
  const items = Array.from({length: 51}, (_, i) => quantity(String(i + 1), "1", "nvidia.com/gpu"));
  const ui = await preview([...items, quantity("8", "6", "nvidia.com/mig-1g.10gb")]);
  resourceFilter(ui, "nvidia.com/gpu");
  const prior = ui.bottomAction("next");
  prior.click();
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 52 · 显示 51–51");
  assert.equal(ui.get("record-resource").value, "nvidia.com/gpu");
  assert.equal(ui.bottomAction("next").disabled, true);
  ui.bottomAction("prev").click();
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 52 · 显示 1–50");
  await ui.replaceItems(items);
  resourceFilter(ui, "nvidia.com/gpu");
  prior.click();
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 51 · 显示 1–50");
  assert.equal(ui.readCount(), 2);
});

test("exact resource type separates prefix-neighbor accelerators and combines with local filters", async () => {
  const ui = await preview([
    quantity("4", "3", "nvidia.com/gpu"),
    quantity("2", "2", "nvidia.com/gpu-shared"),
    quantity("8", "6", "nvidia.com/mig-1g.10gb"),
    quantity("5", "4", "nvidia.com/gpu"),
  ]);
  assert.deepEqual(resourceOptions(ui), ["", "nvidia.com/gpu", "nvidia.com/gpu-shared", "nvidia.com/mig-1g.10gb"]);
  query(ui, "nvidia.com/gpu");
  assert.equal(ui.get("record-count").textContent, "匹配 3 / 4 · 显示 1–3");
  resourceFilter(ui, "nvidia.com/gpu");
  assert.equal(ui.get("record-count").textContent, "匹配 2 / 4 · 显示 1–2");
  assert.equal(metric(ui.view(), "GPU 扩展资源类型"), "3");
  assert.ok(ui.rowTexts().some(row => JSON.stringify(row) === JSON.stringify(["nvidia.com/gpu-shared","1","2","2", "查看明细"])));
  assert.ok(ui.rowTexts().some(row => JSON.stringify(row) === JSON.stringify(["nvidia.com/gpu","2","9","7", "查看明细"])));
  query(ui, "shared");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 4");
  query(ui, "");
  statusFilter(ui, "STALE");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 4");
  statusFilter(ui, "CURRENT");
  assert.equal(ui.get("record-count").textContent, "匹配 2 / 4 · 显示 1–2");
  ui.selectClusters();
  assert.equal(ui.get("record-resource-field").hidden, true);
  assert.deepEqual(resourceOptions(ui), [""]);
  ui.selectGPUs();
  assert.equal(ui.get("record-resource").value, "nvidia.com/gpu");
  assert.equal(ui.get("record-count").textContent, "匹配 2 / 4 · 显示 1–2");
  ui.get("record-reset").click();
  assert.equal(ui.get("record-resource").value, "");
  assert.equal(ui.get("record-count").textContent, "匹配 4 / 4 · 显示 1–4");
  assert.equal(ui.readCount(), 1);
});

test("a single MIG type is named on Dashboard and opens only its reports", async () => {
  const name = "nvidia.com/mig-1g.10gb";
  const ui = await preview([quantity("8", "6", name)]);
  assert.ok(ui.dashboardRows.some(row => JSON.stringify(row) === JSON.stringify([name, "1", "8", "6", "查看明细"])));
  ui.selectDashboard();
  ui.groupAction(name).click();
  assert.equal(ui.get("page-title").textContent, "GPU 资源上报");
  assert.equal(ui.get("record-resource").value, name);
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  assert.equal(ui.readCount(), 1);
});

test("resource summary actions clear conflicting filters and retain full totals", async () => {
  const ui = await preview([
    quantity("4", "3", "nvidia.com/gpu"),
    quantity("2", "2", "nvidia.com/gpu-shared"),
    quantity("8", "6", "nvidia.com/mig-1g.10gb"),
    quantity("1", "1", ""),
  ]);
  query(ui, "shared");
  statusFilter(ui, "STALE");
  resourceFilter(ui, "nvidia.com/gpu-shared");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 4");
  const oldAction = ui.groupAction("nvidia.com/gpu");
  oldAction.click();
  assert.equal(ui.get("record-resource").value, "nvidia.com/gpu");
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.get("record-status").value, "ALL");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 4 · 显示 1–1");
  assert.ok(ui.rowTexts().some(row => JSON.stringify(row) === JSON.stringify(["nvidia.com/gpu-shared", "1", "2", "2", "查看明细"])));
  assert.equal(metric(ui.view(), "Node 上报 Capacity"), "数据不完整");
  ui.groupAction(null).click();
  assert.equal(ui.get("record-resource").value, "!invalid");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 4 · 显示 1–1");
  await ui.replaceItems([quantity("2", "2", "nvidia.com/gpu-shared")]);
  ui.selectDashboard();
  oldAction.click();
  assert.equal(ui.get("page-title").textContent, "资源总览");
  assert.ok(!ui.view().includes("nvidia.com/gpu"));
  assert.equal(ui.readCount(), 2);
});

test("a disappearing exact resource filter never silently widens or exposes an old type in the selector", async () => {
  const original = quantity("4", "3", "nvidia.com/gpu");
  const shared = quantity("2", "2", "nvidia.com/gpu-shared");
  const invalid = quantity("1", "1", "");
  const ui = await preview([original, shared, invalid]);
  assert.deepEqual(resourceOptions(ui), ["", "nvidia.com/gpu", "nvidia.com/gpu-shared", "!invalid"]);
  resourceFilter(ui, "nvidia.com/gpu");
  await ui.replaceItems([shared, invalid]);
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 2");
  assert.equal(ui.get("record-resource").value, "!absent");
  assert.deepEqual(resourceOptions(ui), ["", "nvidia.com/gpu-shared", "!invalid", "!absent"]);
  assert.ok(!ui.get("record-resource").children.some(option => option.textContent === "nvidia.com/gpu"));
  await ui.replaceItems([original, shared, invalid]);
  assert.equal(ui.get("record-resource").value, "nvidia.com/gpu");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 3 · 显示 1–1");
  resourceFilter(ui, "!invalid");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 3 · 显示 1–1");
  ui.get("record-reset").click();
  assert.equal(ui.get("record-count").textContent, "匹配 3 / 3 · 显示 1–3");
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
  assert.ok(ui.rowTexts().some(row => JSON.stringify(row) === JSON.stringify(["nvidia.com/gpu","1","4","3", "查看明细"])));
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

function linkedQuantity(owner, name = "example.com/gpu", capacity = "4", allocatable = "3") {
  return {
    ...quantity(capacity, allocatable, name),
    source: owner.source,
    project_id: owner.project_id,
    source_revision: owner.source_revision,
    observed_at: owner.observed_at,
    expires_at: owner.expires_at,
    resource: {
      kind: "NodeGPUResource", name: owner.resource.name + "/" + name,
      cluster_id: owner.resource.cluster_id, node_uid: owner.resource.uid,
      resource_version: owner.resource.resource_version,
    },
  };
}

test("dashboard GPU-node task counts unique current owners and drills down without a new read", async () => {
  const a = nodeRecord("current-a");
  const b = { ...nodeRecord("current-a", "AVAILABLE"), resource: { ...nodeRecord("current-a").resource, name: "worker-b", cluster_id: "cluster-b" } };
  const stale = { ...nodeRecord("expired"), expires_at: "2026-11-25T00:00:00Z" };
  const foreign = nodeRecord("foreign");
  const recreated = nodeRecord("recreated");
  const mixed = nodeRecord("mixed");
  const ambiguous = nodeRecord("ambiguous");
  const duplicate = { ...ambiguous, resource: { ...ambiguous.resource, resource_version: "43" } };
  const absent = nodeRecord("missing-report");
  const items = [a, b, stale, foreign, recreated, mixed, ambiguous, duplicate, absent,
    linkedQuantity(a), linkedQuantity(a, "example.com/slice"),
    linkedQuantity(b, "example.com/gpu", "0", "0"), linkedQuantity(stale),
    { ...linkedQuantity(foreign), project_id: "different-project" },
    { ...linkedQuantity(recreated), resource: { ...linkedQuantity(recreated).resource, node_uid: "old-uid" } },
    { ...linkedQuantity(mixed), source_revision: "different-revision" },
    linkedQuantity(ambiguous)];
  const ui = await preview(items);
  ui.selectClusters();
  query(ui, "missing-report");
  statusFilter(ui, "UNKNOWN");
  ui.selectDashboard();
  assert.ok(ui.view().includes("查看 GPU 上报节点（2）"));
  ui.click("查看 GPU 上报节点（2）");
  assert.equal(ui.get("page-title").textContent, "集群与节点");
  assert.equal(ui.get("record-node-gpu").value, "CURRENT");
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.get("record-status").value, "ALL");
  assert.equal(ui.get("record-count").textContent, "匹配 2 / 9 · 显示 1–2");
  assert.equal(metric(ui.view(), "节点总量"), "9");
  const visible = ui.rowTexts().filter(row => row.includes("Node UID"));
  assert.ok(visible.some(row => row.includes("worker-a") && row.includes("cluster-a") && row.includes("current-a")));
  assert.ok(visible.some(row => row.includes("worker-b") && row.includes("cluster-b") && row.includes("current-a")));
  assert.ok(!visible.some(row => row.includes("expired") || row.includes("ambiguous") || row.includes("foreign") || row.includes("recreated") || row.includes("mixed")));
  statusFilter(ui, "ATTENTION");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 9 · 显示 1–1");
  ui.click("worker-a");
  ui.click("example.com/gpu");
  ui.click("返回节点详情");
  assert.ok(ui.view().includes("节点观测详情"));
  assert.equal(ui.get("record-node-gpu").value, "CURRENT");
  assert.equal(ui.readCount(), 1);
  await ui.replaceItems(items.filter(item => item !== a && item !== b));
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 7");
  assert.ok(ui.view().includes("没有符合筛选条件的记录"));
  assert.ok(!ui.view().includes("节点观测详情"));
  ui.get("record-reset").click();
  assert.equal(ui.get("record-node-gpu").value, "ALL");
  assert.equal(ui.get("record-count").textContent, "匹配 7 / 7 · 显示 1–7");
  ui.selectDashboard();
  assert.ok(ui.view().includes("查看 GPU 上报节点（0）"));
  ui.click("查看 GPU 上报节点（0）");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 7");
  assert.ok(ui.view().includes("没有符合筛选条件的记录"));
});

test("node detail joins only explicitly owned, same-snapshot GPU resource counters", async () => {
  const owner = nodeRecord("selected-owner");
  const linked = linkedQuantity(owner);
  const reject = (name, extra, resource = {}) => {
    const record = linkedQuantity(owner, "example.com/" + name, "99", "99");
    return { ...record, ...extra, resource: { ...record.resource, ...resource } };
  };
  const rejected = [
    reject("wrong-project", { project_id: "foreign-project" }),
    reject("wrong-cluster", {}, { cluster_id: "foreign-cluster" }),
    reject("recreated-node", {}, { node_uid: "old-uid" }),
    reject("missing-owner", {}, { node_uid: undefined, uid: owner.resource.uid }),
    reject("wrong-name", {}, { name: "other-node/example.com/wrong-name" }),
    reject("old-version", {}, { resource_version: "41" }),
    reject("old-source-revision", { source_revision: "fixture-v41" }),
    reject("old-observation", { observed_at: "2026-11-24T23:59:58Z" }),
    reject("different-expiry", { expires_at: "2026-11-25T00:00:30Z" }),
  ];
  const ui = await preview([owner, nodeRecord("other-owner"), linked,
    linkedQuantity(owner, "example.com/slice", "8", "6"), ...rejected]);
  ui.selectClusters();
  query(ui, "selected-owner");
  ui.click("worker-a");
  const detail = ui.view();
  assert.ok(detail.includes("关联 GPU 资源上报"));
  assert.ok(detail.includes("example.com/gpu") && detail.includes("example.com/slice"));
  assert.ok(detail.includes("观察有效") && detail.some(value => value.includes("不代表 GPU 空闲数")));
  assert.deepEqual(ui.rowTexts().filter(row => row[0]?.startsWith("example.com/")), [
    ["example.com/gpu", "4", "3", "观察有效"], ["example.com/slice", "8", "6", "观察有效"],
  ]);
  assert.ok(!detail.includes("99"), "unrelated counters must not appear");
  for (const item of rejected) assert.ok(!detail.includes(item.reported_quantity.resource_name));
  ui.click("关闭详情");
  assert.ok(!ui.view().includes("example.com/gpu"));
});

test("missing attribution or revision is not interpreted as zero GPU resources", async () => {
  const owner = nodeRecord("selected-owner");
  const noVersion = { ...owner, resource: { ...owner.resource, resource_version: undefined } };
  const ui = await preview([noVersion, linkedQuantity(noVersion)]);
  ui.selectClusters();
  ui.click("worker-a");
  assert.ok(ui.view().includes("没有符合关联证据的 GPU 上报；不代表节点没有 GPU。"));
  assert.ok(!ui.view().includes("example.com/gpu"));
});

test("stale associated counts remain historical, not current capacity", async () => {
  const owner = { ...nodeRecord("selected-owner"), expires_at: "2026-11-25T00:00:00Z" };
  const ui = await preview([owner, linkedQuantity(owner)]);
  ui.selectClusters();
  ui.click("worker-a");
  assert.ok(ui.view().includes("example.com/gpu"));
  assert.ok(ui.view().includes("观察过期"));
  assert.ok(!ui.view().includes("观察有效"));
  assert.deepEqual(ui.rowTexts().find(row => row[0] === "example.com/gpu"), ["example.com/gpu", "4", "3", "观察过期"]);
});

test("GPU reports open a focused evidence view and can navigate both ways to the exact Node", async () => {
  const owner = { ...nodeRecord("selected-owner"), message: "selected-node-diagnosis" };
  const unrelated = { ...nodeRecord("other-owner"), project_id: "other-project", message: "wrong-node-diagnosis" };
  const report = { ...linkedQuantity(owner, "example.com/gpu"), evidence_ref: "gpu-ref-only", message: "gpu-source-message" };
  const ui = await preview([owner, unrelated, report, linkedQuantity(unrelated, "example.com/other")]);
  ui.click("example.com/gpu");
  const detail = ui.view();
  for (const value of ["GPU 资源上报详情", "gpu-ref-only", "gpu-source-message", "selected-owner",
    "查看所属节点", "未验证", "Capacity（上报）", "Allocatable（上报）"]) assert.ok(detail.includes(value), value);
  assert.ok(!detail.includes("节点观测详情"));
  ui.click("查看所属节点");
  assert.ok(ui.view().includes("节点观测详情") && ui.view().includes("selected-node-diagnosis"));
  assert.ok(!ui.view().includes("wrong-node-diagnosis") && !ui.view().includes("example.com/other"));
  ui.click("example.com/gpu");
  assert.ok(ui.view().includes("GPU 资源上报详情") && ui.view().includes("gpu-ref-only"));
  ui.click("返回节点详情");
  assert.ok(ui.view().includes("节点观测详情") && ui.view().includes("selected-node-diagnosis"));
  assert.ok(!ui.view().includes("gpu-ref-only"));
});

test("GPU detail distinguishes explicitly reported zero from invalid or absent counters", async () => {
  const owner = nodeRecord("selected-owner");
  const explicit = linkedQuantity(owner, "example.com/gpu", "10", "0");
  const repeatedZero = linkedQuantity(owner, "example.com/legacy", "00", "00");
  const unavailable = linkedQuantity(owner, "example.com/missing", "10", "invalid");
  const absent = linkedQuantity(owner, "example.com/absent", "10", "3");
  delete absent.reported_quantity.allocatable;
  const ui = await preview([owner, explicit, repeatedZero, unavailable, absent]);
  ui.click("example.com/gpu");
  assert.ok(ui.view().includes("明确上报零值"));
  assert.ok(ui.view().includes("0"), "raw zero must remain a separate value");
  assert.ok(ui.view().includes("未验证"), "reported zero does not verify the physical device");
  assert.ok(!ui.view().includes("未上报或无效"));
  ui.click("关闭 GPU 详情");
  ui.click("example.com/legacy");
  assert.equal(ui.view().filter(text => text === "明确上报零值").length, 2);
  assert.ok(ui.view().includes("00"), "do not normalize the original reported value");
  ui.click("关闭 GPU 详情");
  ui.click("example.com/missing");
  assert.ok(ui.view().includes("未上报或无效"));
  assert.ok(!ui.view().includes("明确上报零值"), "must not convert invalid values to zero");
  ui.click("关闭 GPU 详情");
  ui.click("example.com/absent");
  assert.ok(ui.view().includes("未上报或无效"));
  assert.ok(!ui.view().includes("明确上报零值"), "must not convert absent values to zero");

});

test("selected GPU withdraws the zero badge when a newer refresh omits the count", async () => {
  const name = "example.com/gpu";
  const snapshots = [
    { raw: "0", expected: "0", zero: true },
    { raw: undefined, expected: "未上报或无效", zero: false },
    { raw: "00", expected: "00", zero: true },
    { raw: "invalid", expected: "未上报或无效", zero: false },
    { raw: "2", expected: "2", zero: false },
  ].map(({ raw, expected, zero }, index) => {
    const owner = nodeRecord("persistent-owner");
    owner.source_revision = "fixture-v" + (42 + index);
    owner.resource.resource_version = String(42 + index);
    const report = linkedQuantity(owner, name, "4", raw ?? "0");
    if (raw === undefined) delete report.reported_quantity.allocatable;
    return { items: [owner, report], expected, zero, source: owner.source_revision };
  });
  const ui = await preview(snapshots[0].items);
  ui.click(name);
  for (const [index, snapshot] of snapshots.entries()) {
    if (index) await ui.replaceItems(snapshot.items);
    const detail = ui.view();
    assert.ok(detail.includes("GPU 资源上报详情"), "same resource detail remains selected");
    assert.ok(detail.includes(snapshot.source), "detail uses this refresh's source revision");
    assert.equal(metric(detail, "Capacity（上报）"), "4");
    assert.equal(metric(detail, "Allocatable（上报）"), snapshot.expected);
    assert.equal(detail.filter(value => value === "明确上报零值").length, Number(snapshot.zero));
    assert.ok(detail.includes("未验证"), "a reported count never verifies a physical device");
    assert.equal(ui.readCount(), index + 1);
  }
});

test("GPU detail refuses missing, foreign, mixed-version or ambiguous Node associations", async () => {
  const owner = nodeRecord("selected-owner");
  const valid = linkedQuantity(owner);
  for (const report of [
    { ...valid, project_id: "foreign-project" },
    { ...valid, resource: { ...valid.resource, cluster_id: "foreign-cluster" } },
    { ...valid, resource: { ...valid.resource, node_uid: undefined, uid: "selected-owner" } },
    { ...valid, resource: { ...valid.resource, node_uid: "recreated-uid" } },
    { ...valid, resource: { ...valid.resource, name: "another-node/example.com/gpu" } },
    { ...valid, resource: { ...valid.resource, resource_version: "other-version" } },
    { ...valid, source_revision: "wrong-source-revision" },
    { ...valid, expires_at: "2026-11-25T00:00:30Z" },
  ]) {
    const ui = await preview([owner, report]);
    ui.click("example.com/gpu");
    assert.ok(ui.view().includes("GPU 资源上报详情"));
    assert.ok(ui.view().includes("没有唯一且同版本的关联节点；不根据名称推断。"));
    assert.ok(!ui.view().includes("查看所属节点"));
  }
  const duplicate = { ...owner, resource: { ...owner.resource, resource_version: "another-revision" } };
  const ambiguous = await preview([owner, duplicate, valid]);
  ambiguous.click("example.com/gpu");
  assert.ok(!ambiguous.view().includes("查看所属节点"));
  assert.ok(ambiguous.view().includes("没有唯一且同版本的关联节点；不根据名称推断。"));
});

test("GPU detail marks expired evidence and never claims device readiness", async () => {
  const owner = { ...nodeRecord("selected-owner", "AVAILABLE"), expires_at: "2026-11-25T00:00:00Z" };
  const ui = await preview([owner, { ...linkedQuantity(owner), status: "AVAILABLE" }]);
  ui.click("example.com/gpu");
  assert.ok(ui.view().includes("GPU 资源上报详情") && ui.view().includes("观察过期"));
  assert.ok(!ui.view().includes("正常"));
  ui.click("查看所属节点");
  assert.ok(ui.view().includes("节点观测详情") && ui.view().includes("观察过期"));
});

test("details do not reveal a different observation when search removes the selected node", async () => {
  const ui = await preview([{
    source: "synthetic/demo", project_id: "demo-project", status: "AVAILABLE",
    resource: {kind: "Node", name: "demo-node", cluster_id: "demo-cluster", uid: "uid-1"},
    observed_at: "2026-11-24T23:59:59Z", expires_at: "2026-11-25T00:01:00Z",
    evidence_ref: "only-ref",
  }]);
  ui.selectClusters();
  ui.click("demo-node");
  assert.ok(ui.view().includes("only-ref"));
  query(ui, "nothing-matches");
  assert.equal(ui.view().includes("only-ref"), false);
  query(ui, "");
  assert.equal(ui.view().includes("only-ref"), false);
});

test("Dashboard attention entry reuses the shared filter and clears focus when filtered out", async () => {
  const ui = await preview([nodeRecord("ready", "AVAILABLE", ""), nodeRecord("attention")]);
  ui.selectDashboard();
  ui.click("查看需关注节点");
  assert.equal(ui.get("record-status").value, "ATTENTION");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 2 · 显示 1–1");
  ui.click("worker-a");
  assert.ok(ui.view().includes("节点观测详情"));
  statusFilter(ui, "AVAILABLE");
  assert.ok(!ui.view().includes("节点观测详情"));
  assert.equal(ui.readCount(), 1);
});

test("Dashboard starts with a health-aware task choice, not an empty alert list", async () => {
  const ui = await preview([nodeRecord("ready", "AVAILABLE", ""), quantity("4", "3")]);
  ui.selectClusters();
  statusFilter(ui, "ATTENTION");
  ui.selectDashboard();
  assert.ok(ui.view().includes("1 个节点 Ready 观察正常"));
  assert.ok(!ui.view().includes("查看需关注节点"));
  ui.click("查看全部节点");
  assert.equal(ui.get("record-status").value, "ALL");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  ui.selectGPUs();
  query(ui, "not-found");
  statusFilter(ui, "STALE");
  resourceFilter(ui, "example.com/gpu");
  ui.selectDashboard();
  ui.click("查看 GPU 资源上报");
  assert.equal(ui.get("page-title").textContent, "GPU 资源上报");
  assert.deepEqual([ui.get("record-query").value, ui.get("record-status").value, ui.get("record-resource").value], ["", "ALL", ""]);
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  assert.equal(ui.readCount(), 1);
});

test("Dashboard attention counts drill into each effective Node state without claiming device health", async () => {
  const ui = await preview([
    nodeRecord("ready", "AVAILABLE", ""), nodeRecord("degraded"),
    nodeRecord("not-ready", "UNAVAILABLE", "NODE_NOT_READY"),
    nodeRecord("unknown", "UNKNOWN", "NODE_READY_UNKNOWN"),
    { ...nodeRecord("expired", "AVAILABLE", ""), expires_at: "2026-11-25T00:00:00Z" },
    { ...nodeRecord("future", "AVAILABLE", ""), observed_at: "2026-11-25T00:00:10Z" },
    quantity("4"),
  ]);
  assert.ok(ui.dashboard.includes("5 个节点需要关注"));
  assert.ok(ui.dashboard.some(value => value.includes("不代表 GPU 物理设备健康")));
  for (const [status, count] of Object.entries({ DEGRADED: 1, UNAVAILABLE: 1, UNKNOWN: 2, STALE: 1 })) {
    ui.selectDashboard();
    const action = ui.attentionAction(status);
    assert.equal(action.disabled, false);
    assert.equal(action.children[1].textContent, String(count));
    action.click();
    assert.equal(ui.get("record-status").value, status);
    assert.equal(ui.get("record-count").textContent, `匹配 ${count} / 6 · 显示 1–${count}`);
  }
  ui.selectDashboard();
  ui.click("查看需关注节点");
  assert.equal(ui.get("record-count").textContent, "匹配 5 / 6 · 显示 1–5");
  assert.equal(ui.readCount(), 1);
  ui.selectDashboard();
  const staleAction = ui.attentionAction("STALE");
  await ui.replaceItems([nodeRecord("ready", "AVAILABLE", ""), nodeRecord("degraded")]);
  for (const status of ["UNAVAILABLE", "UNKNOWN", "STALE"]) {
    const action = ui.attentionAction(status);
    assert.equal(action.disabled, true);
    assert.equal(action.children[1].textContent, "0");
    action.click();
    assert.equal(ui.get("page-title").textContent, "资源总览");
  }
  staleAction.click();
  assert.equal(ui.get("page-title").textContent, "资源总览");
});

test("GPU and Node cross-links locate the destination page beyond the first 50 records", async () => {
  const nodes = Array.from({ length: 51 }, (_, i) => {
    const n = nodeRecord("uid-" + i);
    return { ...n, resource: { ...n.resource, name: "node-" + i } };
  });
  const reports = nodes.map((n, i) => linkedQuantity(n, "example.com/gpu-" + i));
  const ui = await preview([...nodes, ...reports]);
  query(ui, "gpu-50");
  ui.click("example.com/gpu-50");
  ui.click("查看所属节点");
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 51 · 显示 51–51");
  assert.ok(ui.view().includes("节点观测详情") && ui.view().includes("uid-50"));
  ui.click("example.com/gpu-50");
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 51 · 显示 51–51");
  assert.ok(ui.view().includes("GPU 资源上报详情") && ui.view().includes("uid-50"));
  ui.get("record-prev").click();
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
  assert.equal(ui.readCount(), 1);
});

function pagedInventory() {
  const nodes = Array.from({ length: 51 }, (_, i) => {
    const n = nodeRecord("uid-" + i);
    return { ...n, resource: { ...n.resource, name: "worker-" + i } };
  });
  return [...nodes, ...nodes.map((n, i) => linkedQuantity(n, "example.com/gpu", String(i + 1)))];
}

test("a refreshed Node stays open on its new page without discarding the current filters", async () => {
  const items = pagedInventory();
  const ui = await preview(items);
  ui.selectClusters();
  query(ui, "worker-");
  statusFilter(ui, "DEGRADED");
  ui.click("worker-0");
  assert.ok(ui.view().includes("节点观测详情"));
  const updated = items.map(item => item.resource.uid === "uid-0"
    ? {...item, message: "fresh operator evidence"} : item).reverse();
  await ui.replaceItems(updated);
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 51 · 显示 51–51");
  assert.equal(ui.get("record-query").value, "worker-");
  assert.equal(ui.get("record-status").value, "DEGRADED");
  assert.ok(ui.view().includes("节点观测详情") && ui.view().includes("fresh operator evidence"));
  assert.equal(ui.readCount(), 2);
  ui.get("record-prev").click();
  assert.ok(!ui.view().includes("节点观测详情"));
  ui.get("record-next").click();
  assert.ok(!ui.view().includes("节点观测详情"), "paging back must not reopen a closed detail");
});

test("a refreshed GPU report follows only its unique owning identity, not a row position", async () => {
  const items = pagedInventory();
  const ui = await preview(items);
  query(ui, "example.com/gpu");
  statusFilter(ui, "CURRENT");
  ui.click("example.com/gpu"); // first report belongs to uid-0
  assert.ok(ui.view().includes("GPU 资源上报详情"));
  const updated = items.map(item => item.resource.node_uid === "uid-0"
    ? {...item, message: "fresh counter evidence"} : item).reverse();
  await ui.replaceItems(updated);
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 51 · 显示 51–51");
  assert.equal(ui.get("record-status").value, "CURRENT");
  assert.ok(ui.view().includes("GPU 资源上报详情") && ui.view().includes("fresh counter evidence"));
  assert.ok(ui.view().includes("uid-0"));
  await ui.replaceItems(updated.map(item => item.resource.node_uid === "uid-0"
    ? {...item, resource: {...item.resource, node_uid: "replacement-uid"}} : item));
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
  assert.ok(!ui.view().includes("fresh counter evidence"));
  assert.equal(ui.readCount(), 3);
});

test("refresh closes a selected Node excluded by the existing status filter", async () => {
  const items = pagedInventory();
  const ui = await preview(items);
  ui.selectClusters();
  statusFilter(ui, "DEGRADED");
  ui.click("worker-0");
  assert.ok(ui.view().includes("节点观测详情"));
  await ui.replaceItems(items.map(item => item.resource.uid === "uid-0"
    ? {...item, status: "AVAILABLE"} : item).reverse());
  assert.equal(ui.get("record-count").textContent, "匹配 50 / 51 · 显示 1–50");
  assert.ok(!ui.view().includes("节点观测详情"));
  assert.equal(ui.get("record-status").value, "DEGRADED");
  statusFilter(ui, "ALL");
  assert.ok(!ui.view().includes("节点观测详情"));
});

async function transitions({ observedIn = 0, includeGPU = false } = {}) {
  let uid = "fixture-uid";
  let gpuUID = "fixture-uid";
  let gpuCapacity = "4";
  let gpuCount = 1;
  let now = Date.parse("2026-11-25T00:00:00Z");
  let result = "success";
  let reads = 0;
  const timers = new Map();
  let nextTimer = 0;
  const ids = new Map();
  const doc = { activeElement: null, visibilityState: "visible" };
  function find(element, predicate) {
    if (predicate(element)) return element;
    for (const child of element.children) {
      const found = find(child, predicate);
      if (found) return found;
    }
  }
  const create = tag => {
    const element = new Element(tag);
    element.scrollLeft = 0;
    element.focus = () => { doc.activeElement = element; };
    element.replaceChildren = () => {
      if (find(element, child => child === doc.activeElement)) doc.activeElement = null;
      element.children = [];
    };
    element.querySelectorAll = selector => {
      const matches = [];
      find(element, child => {
        if (selector === ".table-wrap" && child.className === "table-wrap") matches.push(child);
        return false;
      });
      return matches;
    };
    return element;
  };
  const get = (id) => {
    if (ids.has("view")) {
      const found = find(ids.get("view"), element => element.id === id);
      if (found) return found;
    }
    if (/^(node-record-|gpu-report-|gpu-group-|gpu-comparison-|record-table-|node-detail-close$|gpu-detail-close$|gpu-owner-link$|node-attention-|dashboard-gpu-action$|dashboard-gpu-nodes-action$)/.test(id)) return null;
    if (!ids.has(id)) ids.set(id, create());
    return ids.get(id);
  };
  const events = new Element();
  const dashboard = create("button");
  dashboard.dataset = { page: "dashboard" };
  const clusters = create("button");
  clusters.dataset = { page: "clusters" };
  const gpus = create("button");
  gpus.dataset = { page: "gpus" };
  let clockJump = null;
  class Clock extends Date {
    static now() {
      const value = now;
      if (clockJump && --clockJump.reads === 0) {
        now += clockJump.ms;
        clockJump = null;
      }
      return value;
    }
  }

  await vm.runInNewContext(app, {
    Date: Clock, AbortSignal,
    Node: Element,
    document: Object.assign(doc, {
      getElementById: get,
      createElement: create,
      querySelectorAll: () => [dashboard, clusters, gpus],
      addEventListener: events.addEventListener.bind(events),
    }),
    fetch: async () => {
      reads++;
      if (result === "failure") return { ok: false };
      return {
        ok: true,
        json: async () => ({
          data_mode: "demo",
          generated_at: new Date(now).toISOString(),
          items: [{
            source: "synthetic/demo", source_revision: "fixture-v1",
            project_id: "demo-project",
            status: "AVAILABLE",
            observed_at: new Date(now + observedIn).toISOString(),
            expires_at: new Date(now + 1000).toISOString(),
            resource: { kind: "Node", name: "fixture-node", cluster_id: "cluster-a", uid, resource_version: "fixture-v1" },
          }, ...(includeGPU ? Array.from({length: gpuCount}, () => ({
            ...quantity(gpuCapacity, "3"),
            project_id: "demo-project", source_revision: "fixture-v1",
            resource: {kind: "NodeGPUResource", name: "fixture-node/example.com/gpu", cluster_id: "cluster-a", node_uid: gpuUID, resource_version: "fixture-v1"},
            observed_at: new Date(now + observedIn).toISOString(),
            expires_at: new Date(now + 1000).toISOString(),
          })) : [])],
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
    active: () => doc.activeElement,
    find: predicate => find(get("view"), predicate),
    view: () => text(get("view")),
    showDashboard: () => dashboard.click(),
    showGPUs: () => gpus.click(),
    click: (label) => clickViewButton(get("view"), label),
    replaceUID: (value) => { uid = value; },
    replaceGPUOwner: (value) => { gpuUID = value; },
    replaceGPUCapacity: (value) => { gpuCapacity = value; },
    replaceGPUCount: (value) => { gpuCount = value; },
    readCount: () => reads,
    timers: () => timers.size,
    jumpAfterClockReads: (reads, ms) => { clockJump = { reads, ms }; },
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

test("passive expiry restores the exact focused Node row and horizontal reading position", async () => {
  const ui = await transitions();
  const old = ui.find(element => element.textContent === "fixture-node" && typeof element.click === "function");
  const table = ui.get("view").querySelectorAll(".table-wrap")[0];
  old.focus();
  table.scrollLeft = 240;
  ui.advance(1000);
  const next = ui.find(element => element.textContent === "fixture-node" && typeof element.click === "function");
  assert.notEqual(next, old, "the view was repainted");
  assert.equal(ui.active(), next, "keyboard focus stays on the exact row");
  assert.equal(ui.get("view").querySelectorAll(".table-wrap")[0].scrollLeft, 240);
  assert.equal(ui.readCount(), 1);
});

test("Dashboard attention action retains keyboard focus across passive expiry", async () => {
  const ui = await transitions();
  ui.showDashboard();
  const old = ui.find(element => element.textContent === "查看全部节点" && typeof element.click === "function");
  old.focus();
  ui.advance(1000);
  const updated = ui.find(element => element.textContent === "查看需关注节点" && typeof element.click === "function");
  assert.notEqual(updated, old, "the view was repainted");
  assert.equal(ui.active(), updated, "keyboard focus stays on the attention action");
  updated.click();
  assert.equal(ui.get("record-status").value, "ATTENTION");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  assert.equal(ui.active(), ui.get("record-status"));
  assert.equal(ui.readCount(), 1);
});

test("Detached Dashboard attention actions cannot reapply filters after denial or a replaced snapshot", async () => {
  const ui = await transitions();
  ui.showDashboard();
  const old = ui.find(element => element.textContent === "查看全部节点" && typeof element.click === "function");
  const oldGPU = ui.find(element => element.textContent === "查看 GPU 资源上报" && typeof element.click === "function");
  await ui.refresh("failure");
  old.click();
  oldGPU.click();
  assert.equal(ui.get("page-title").textContent, "资源总览");
  await ui.refresh("success");
  old.click();
  oldGPU.click();
  assert.equal(ui.get("page-title").textContent, "资源总览");
  ui.click("查看全部节点");
  assert.equal(ui.get("record-status").value, "ALL");
});

test("Dashboard category actions appear at expiry, retain same-snapshot focus and disappear on read failure", async () => {
  const ui = await transitions();
  ui.showDashboard();
  assert.equal(ui.get("node-attention-STALE"), null);
  ui.advance(1000);
  const action = ui.get("node-attention-STALE");
  assert.equal(action.disabled, false);
  assert.equal(action.children[1].textContent, "1");
  action.focus();
  ui.resume();
  assert.equal(ui.active(), ui.get("node-attention-STALE"));
  assert.equal(ui.readCount(), 1);
  await ui.refresh("failure");
  assert.equal(ui.get("node-attention-STALE"), null);
  action.click();
  assert.equal(ui.get("page-title").textContent, "资源总览");
});

test("GPU table is keyboard reachable and its scroll position survives passive repaint", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.showGPUs();
  const table = ui.get("view").querySelectorAll(".table-wrap").at(-1);
  assert.equal(table.tabIndex, 0, "read-only table can be scrolled with keyboard");
  table.focus();
  table.scrollLeft = 312;
  ui.advance(1000);
  const updated = ui.get("view").querySelectorAll(".table-wrap").at(-1);
  assert.equal(ui.active(), updated);
  assert.equal(updated.scrollLeft, 312);
});

test("a refresh cannot transfer focus by array index to a recreated Node", async () => {
  const ui = await transitions();
  ui.find(element => element.textContent === "fixture-node" && typeof element.click === "function").focus();
  ui.replaceUID("fresh-uid");
  await ui.refresh("success");
  assert.equal(ui.active(), ui.get("record-query"));
  assert.ok(ui.view().includes("fresh-uid"));
});

test("closing a Node detail returns keyboard focus to its visible trigger", async () => {
  const ui = await transitions();
  ui.click("fixture-node");
  assert.equal(ui.active(), ui.get("node-detail-close"));
  ui.click("关闭详情");
  assert.equal(ui.active(), ui.find(element => element.textContent === "fixture-node" && typeof element.click === "function"));
});

test("a single render uses one time for Node metrics, filters, detail and status at the expiry boundary", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.click("fixture-node");
  statusFilter(ui, "AVAILABLE");
  ui.advance(999, false);
  // First paint starts while current; the clock crosses expiry between reads.
  ui.jumpAfterClockReads(2, 1);
  ui.resume();
  assert.equal(metric(ui.view(), "节点总量"), "1");
  assert.equal(metric(ui.view(), "Ready 节点"), "1");
  assert.equal(metric(ui.view(), "需关注 / 不可用"), "0");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  assert.ok(ui.view().includes("节点观测详情") && ui.view().includes("观察有效"));
  assert.ok(ui.view().includes("来源报告节点 Ready；不证明 GPU 可用。"));
  assert.ok(!ui.view().includes("观察过期"));
  assert.equal(ui.timers(), 1);
  ui.advance(1);
  assert.equal(metric(ui.view(), "Ready 节点"), "0");
  assert.equal(metric(ui.view(), "需关注 / 不可用"), "1");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 1");
  assert.ok(!ui.view().includes("节点观测详情"));
  assert.equal(ui.readCount(), 1);
});

test("GPU totals, filtered rows and diagnostic detail use the same clock and immediately repaint if it crosses expiry", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.showGPUs();
  ui.click("example.com/gpu");
  statusFilter(ui, "CURRENT");
  ui.advance(999, false);
  ui.jumpAfterClockReads(1, 1);
  ui.resume();
  assert.equal(metric(ui.view(), "Node 上报 Capacity"), "4");
  assert.equal(metric(ui.view(), "Node 上报 Allocatable"), "3");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  assert.ok(ui.view().includes("GPU 资源上报详情"));
  assert.ok(ui.view().includes("仅上报资源总量；不能确认空闲或物理设备状态。"));
  assert.equal(ui.timers(), 1, "expired during paint schedules immediate repaint");
  ui.advance(0);
  assert.equal(metric(ui.view(), "Node 上报 Capacity"), "观察过期");
  assert.equal(metric(ui.view(), "Node 上报 Allocatable"), "观察过期");
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 1");
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
  assert.equal(ui.readCount(), 1);
});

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

test("GPU comparison updates on expiry and clears on failure without another API read", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.showGPUs();
  assert.ok(ui.view().includes("差异 1 · 相等 0 · 不可比较 0"));
  const previous = ui.find(item => item.id === "gpu-comparison-LOWER");
  previous.focus();
  ui.advance(500);
  assert.equal(ui.active().id, "gpu-comparison-LOWER");
  ui.click("查看差异记录");
  assert.equal(ui.active(), ui.get("record-comparison"));
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  ui.advance(500);
  assert.ok(ui.view().includes("差异 0 · 相等 0 · 不可比较 1"));
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 1");
  assert.equal(ui.readCount(), 1);
  // The old action cannot switch the filter after its evidence expires.
  previous.click();
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 1");
  ui.click("查看不可比较记录");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  await ui.refresh("failure");
  assert.equal(ui.get("record-comparison").value, "ALL");
  assert.equal(ui.get("record-comparison-field").hidden, true);
  assert.ok(!ui.view().includes("差异 0 · 相等 0 · 不可比较 1"));
  await ui.refresh("success");
  assert.equal(ui.get("record-comparison").value, "ALL");
  assert.ok(ui.view().includes("差异 1 · 相等 0 · 不可比较 0"));
});

test("open node details reflect expiry and disappear on a failed refresh", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.click("fixture-node");
  assert.ok(ui.view().includes("fixture-uid"));
  assert.ok(ui.view().includes("example.com/gpu") && ui.view().includes("观察有效"));
  ui.advance(1000);
  assert.ok(ui.view().includes("fixture-uid"));
  assert.ok(ui.view().includes("观察过期"));
  assert.ok(ui.view().includes("example.com/gpu"));
  assert.ok(!ui.view().includes("观察有效"));
  await ui.refresh("failure");
  assert.equal(ui.view().includes("fixture-uid"), false);
  assert.ok(!ui.view().includes("example.com/gpu"));
  await ui.refresh("success");
  assert.equal(ui.view().includes("节点观测详情"), false);
});

test("GPU detail updates the uniquely identified counter, clears on owner change or failure", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.showGPUs();
  ui.click("example.com/gpu");
  assert.ok(ui.view().includes("GPU 资源上报详情"));
  ui.advance(1000);
  assert.ok(ui.view().includes("GPU 资源上报详情") && ui.view().includes("观察过期"));
  assert.equal(ui.readCount(), 1);
  ui.replaceGPUCapacity("9");
  await ui.refresh("success");
  assert.ok(ui.view().includes("GPU 资源上报详情"));
  assert.ok(ui.view().includes("9") && !ui.view().includes("观察过期"));
  ui.replaceGPUOwner("replacement-uid");
  ui.replaceUID("replacement-uid");
  await ui.refresh("success");
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
  ui.click("example.com/gpu");
  assert.ok(ui.view().includes("查看所属节点") && ui.view().includes("replacement-uid"));
  await ui.refresh("failure");
  assert.ok(!ui.view().includes("GPU 资源上报详情") && !ui.view().includes("replacement-uid"));
  await ui.refresh("success");
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
});

test("GPU detail does not carry ambiguous or missing ownership into later snapshots", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.showGPUs();
  ui.click("example.com/gpu");
  ui.replaceGPUCount(2);
  await ui.refresh("success");
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
  ui.click("example.com/gpu");
  assert.ok(ui.view().includes("GPU 资源上报详情"));
  ui.replaceGPUCount(1);
  await ui.refresh("success");
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
  ui.replaceGPUOwner(undefined);
  await ui.refresh("success");
  ui.click("example.com/gpu");
  assert.ok(ui.view().includes("GPU 资源上报详情"));
  assert.ok(!ui.view().includes("查看所属节点"));
  await ui.refresh("success");
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
});

test("a refresh cannot retarget an open detail to a recreated Node with the same name", async () => {
  const ui = await transitions({ includeGPU: true });
  ui.click("fixture-node");
  assert.ok(ui.view().includes("fixture-uid"));
  ui.replaceUID("new-uid");
  await ui.refresh("success");
  assert.ok(ui.view().includes("fixture-node"));
  assert.equal(ui.view().includes("节点观测详情"), false);
  assert.equal(ui.view().includes("fixture-uid"), false);
  ui.click("fixture-node");
  assert.ok(ui.view().includes("节点观测详情"));
  assert.ok(ui.view().includes("new-uid"));
  assert.ok(!ui.view().includes("example.com/gpu"), "old UID resource counters must not follow recreated Node");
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
  const demo = { data_mode: "demo", generated_at: "2026-11-25T00:00:00Z", items: [nodeRecord("fixture")] };
  const live = { ...demo, data_mode: "live", items: [{ ...demo.items[0], source: "kubernetes/core/v1/node.status" }] };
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
    ["null item", "demo", [{ ...demo, items: [null] }], false, 1],
    ["missing response timestamp", "demo", [{ ...demo, generated_at: undefined }], false, 1],
    ["invalid response timestamp", "demo", [{ ...demo, generated_at: "not-a-time" }], false, 1],
    ["missing resource", "live", [session, { ...live, items: [{ ...live.items[0], resource: null }] }], false, 2],
  ];
  for (const [name, mode, replies, ok, count] of cases) {
    const paths = [];
    const fetcher = async (path, options) => {
      paths.push(path);
      assert.equal(options.cache, "no-store");
      assert.equal(options.credentials, "same-origin");
      assert.equal(options.redirect, "error");
      assert.ok(options.signal instanceof AbortSignal);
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

test("Live source diagnosis is fenced to the same session as its read", async () => {
  const { readSnapshot } = await preview([]);
  const session = { authenticated: true, project_id: "project-a", csrf_token: "session-a" };
  const failure = { ok: false, status: 502, json: async () => ({
    code: "OBSERVATION_SOURCE_FAILED", reason_code: "SOURCE_PERMISSION",
  }) };
  for (const [after, expected] of [
    [session, "source-permission"],
    [{ ...session, csrf_token: "session-b" }, undefined],
    [null, null],
  ]) {
    let calls = 0;
    await assert.rejects(readSnapshot("live", async () => {
      if (++calls === 2) return failure;
      const identity = calls === 1 ? session : after;
      return { ok: identity !== null, status: identity ? 200 : 401, json: async () => identity };
    }), error => error.recovery === expected);
    assert.equal(calls, 3);
  }
});

test("GPU reference reads are explicit, session-fenced and accept only bounded public summaries", async () => {
  const { readSnapshot } = await preview([]);
  const session = { authenticated: true, project_id: "project-a", csrf_token: "session-a" };
  const snapshot = { data_mode: "live", generated_at: "2026-11-25T00:00:00Z", items: [] };
  const summary = (a, b) => ({ state: "MATCHED_REFERENCES", counts: {
    same_resource_plugin_references: a, namespace_claim_references: b,
  } });
  for (const [status, body, expected] of [
    [200, summary(2, 1), { state: "MATCHED_REFERENCES", plugin: 2, claim: 1 }],
    [200, summary(0, 65536), { state: "MATCHED_REFERENCES", plugin: 0, claim: 65536 }],
    ...["UNKNOWN", "STALE", "CONFLICT"].map(state => [200, { state }, { state }]),
    [404, null, { state: "NOT_ENABLED" }],
    [502, { message: "PRIVATE_SOURCE" }, { state: "FAILED" }],
    [200, summary(0, 0), { state: "FAILED" }],
    [200, summary(-1, 2), { state: "FAILED" }],
    [200, summary(65536, 1), { state: "FAILED" }],
    [200, summary(1.5, 2), { state: "FAILED" }],
    [200, summary("1", 2), { state: "FAILED" }],
    [200, { state: "UNKNOWN", counts: { same_resource_plugin_references: 99 } }, { state: "FAILED" }],
    [200, { ...summary(1, 2), device_id: "PRIVATE_DEVICE" }, { state: "FAILED" }],
    [200, { state: "FREE" }, { state: "FAILED" }],
    [200, null, { state: "FAILED" }],
  ]) {
    const paths = [];
    let result;
    const fetcher = async (path, options) => {
      paths.push(path);
      assert.equal(options.cache, "no-store");
      assert.equal(options.credentials, "same-origin");
      assert.equal(options.redirect, "error");
      if (path.endsWith("/session")) return { ok: true, json: async () => session };
      if (path.endsWith("/observations")) return { ok: true, json: async () => snapshot };
      assert.equal(path, "/api/v1/gpu-references");
      return { ok: status === 200, status, json: async () => body };
    };
    assert.equal(await readSnapshot("live", fetcher, null, value => { result = value; }), snapshot);
    assert.deepEqual(JSON.parse(JSON.stringify(result)), expected);
    assert.deepEqual(paths, ["/api/v1/console/session", "/api/v1/observations", "/api/v1/gpu-references", "/api/v1/console/session"]);
  }
  let calls = 0, released = false;
  await assert.rejects(readSnapshot("live", async path => {
    calls++;
    const body = path.endsWith("/observations") ? snapshot : path.endsWith("/gpu-references") ? summary(2, 1) :
      calls === 1 ? session : { ...session, csrf_token: "session-b" };
    return { ok: true, json: async () => body };
  }, null, () => { released = true; }), /session or scope changed/);
  assert.equal(calls, 4);
  assert.equal(released, false, "a replaced session must not receive reference data");
});

test("live login and logout reuse same-origin endpoints and reject unverified responses", async () => {
  const { login, logout } = await preview([]);
  const calls = [];
  const fetcher = async (path, options) => {
    calls.push([path, options]);
    assert.equal(options.cache, "no-store");
    assert.equal(options.credentials, "same-origin");
    assert.equal(options.redirect, "error");
    assert.ok(options.signal instanceof AbortSignal);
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


async function liveLifecycle(load, snapshot = (n, record) => record(n === 2 ? "invalidated-node" : "current-node"), initiallyAuthenticated = true) {
  const ids = new Map();
  const doc = new Element();
  const find = (root, predicate) => {
    if (predicate(root)) return root;
    for (const child of root.children) {
      const found = find(child, predicate);
      if (found) return found;
    }
  };
  const create = tag => {
    const element = new Element(tag);
    element.focus = () => { doc.activeElement = element; };
    element.replaceChildren = () => {
      if (find(element, child => child === doc.activeElement)) doc.activeElement = doc.body;
      element.children = [];
    };
    return element;
  };
  const get = (id) => {
    if (["gpu-reference-action", "dashboard-gpu-reference-action", "dashboard-gpu-nodes-action", "gpu-detail-reference-action", "gpu-reference-return", "gpu-detail-close", "gpu-offline-guide", "gpu-offline-guide-toggle"].includes(id)) return find(get("view"), child => child.id === id) ?? null;
    if (!ids.has(id)) ids.set(id, create());
    return ids.get(id);
  };
  const dashboard = new Element();
  dashboard.dataset = { page: "dashboard" };
  const clusters = new Element();
  clusters.dataset = { page: "clusters" };
  const gpus = new Element();
  gpus.dataset = { page: "gpus" };
  Object.assign(doc, { body: { dataset: { mode: "live" } }, visibilityState: "visible",
    getElementById: get, createElement: create, querySelectorAll: () => [dashboard, clusters, gpus] });
  doc.activeElement = doc.body;
  const win = new Element();
  const session = { authenticated: true, project_id: "project-a", csrf_token: "fixture-session" };
  const record = (name) => ({
    data_mode: "live", generated_at: new Date().toISOString(), items: (() => {
      const owner = {
        source: "kubernetes/core/v1/node.status", project_id: "project-a", status: "AVAILABLE", source_revision: "42",
        observed_at: new Date(Date.now()-1000).toISOString(), expires_at: new Date(Date.now()+60000).toISOString(),
        resource: { kind: "Node", name, cluster_id: "cluster-a", uid: "uid-" + name, resource_version: "42" },
      };
      return [owner, linkedQuantity(owner, "example.com/gpu")];
    })(),
  });
  let resolveRead, reads = 0, sessionReads = 0, authenticated = initiallyAuthenticated;
  let failLogout = false, loginStatus = 0, observationStatus = 0, observationError, sessionFailure, interval;
  let referenceReads = 0, referenceBody = { state: "UNKNOWN" }, referenceStatus = 200;
  let deadlineController, stalledSignal;
  const deadlines = { timeout(ms) {
    assert.equal(ms, 35000, "browser deadline must allow the 30s server write timeout");
    deadlineController = new AbortController();
    return deadlineController.signal;
  } };
  const loginAttempts = [];
  const gate = new Promise(resolve => { resolveRead = resolve; });
  const fetcher = async (path, options) => {
    if (path.endsWith("/session")) {
      sessionReads++;
      if (sessionFailure) return sessionFailure();
      return { ok: authenticated, status: authenticated ? 200 : 401, json: async () => session };
    }
    if (path.endsWith("/login")) {
      loginAttempts.push(JSON.parse(options.body));
      if (loginStatus) return { ok: false, status: loginStatus };
      authenticated = true;
      return { ok: true, json: async () => ({ authenticated: true }) };
    }
    if (path.endsWith("/logout")) {
      if (failLogout) return { ok: false };
      authenticated = false;
      return { ok: true, status: 204 };
    }
    if (path.endsWith("/gpu-references")) {
      referenceReads++;
      return { ok: referenceStatus === 200, status: referenceStatus, json: async () => referenceBody };
    }
    if (path.endsWith("/observations")) {
      const n = ++reads;
      if (n === 2) {
        stalledSignal = options.signal;
        await Promise.race([gate, new Promise((_, reject) => {
          stalledSignal?.addEventListener("abort", () => reject(stalledSignal.reason), { once: true });
        })]);
      }
      if (observationStatus) return { ok: false, status: observationStatus, json: async () => observationError };
      return { ok: true, json: async () => snapshot(n, record) };
    }
    throw new Error("unexpected path");
  };
  // Keep the cryptographic comparison real but deterministic in this VM.
  const crypto = { subtle: { digest: async (algorithm, bytes) => {
    assert.equal(algorithm, "SHA-256");
    return createHash("sha256").update(bytes).digest();
  } } };
  let repaint;
  const ready = load({ document: doc, window: win, Node: Element, fetch: fetcher, crypto, TextEncoder, AbortSignal: deadlines,
    setTimeout: fn => { repaint = fn; return 1; }, clearTimeout: () => { repaint = null; }, setInterval: fn => { interval = fn; } });
  await ready;
  return { get, doc, win, selectDashboard: () => dashboard.click(), selectClusters: () => clusters.click(), selectGPUs: () => gpus.click(),
    reads: () => reads, resolveRead, tick: () => interval(), repaint: () => repaint(),
    referenceReads: () => referenceReads,
    setReference: (body, status = 200) => { referenceBody = body; referenceStatus = status; },
    expireRead: () => {
      assert.ok(stalledSignal, "stalled browser fetch has no deadline");
      assert.equal(stalledSignal, deadlineController.signal);
      deadlineController.abort(new DOMException("deadline elapsed", "TimeoutError"));
    },
    failLogout: (fail = true) => { failLogout = fail; },
    failLogin: (status) => { loginStatus = status; },
    failObservation: (status, error) => { observationStatus = status; observationError = error; },
    failSession: (failure = null) => { sessionFailure = failure; },
    expireSession: () => { authenticated = false; },
    replaceSession: () => { session.csrf_token += "-replacement"; },
    sessionReads: () => sessionReads,
    loginAttempts: () => loginAttempts,
    view: () => text(get("view")),
    click: (label) => clickViewButton(get("view"), label),
    hide: () => { doc.visibilityState = "hidden"; doc.visibilitychange(); },
    show: () => { doc.visibilityState = "visible"; doc.visibilitychange(); } };
}

test("Live malformed inventory clears old evidence and a fresh valid read recovers", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), (n, record) => {
    const payload = record("current-node");
    if (n === 2) payload.items[1].resource.name = { invalid: true };
    return payload;
  });
  ui.selectGPUs();
  assert.equal(metric(ui.view(), "Node 上报 Capacity"), "4");
  const pending = ui.get("refresh").click();
  ui.resolveRead();
  await pending;
  assert.equal(ui.get("connection").textContent, "Live 数据读取或验证失败，请刷新重试。");
  assert.ok(!ui.view().includes("Node 上报 Capacity"));
  assert.equal(ui.get("source").textContent, "未验证");
  await ui.get("refresh").click();
  assert.equal(metric(ui.view(), "Node 上报 Capacity"), "4");
  assert.equal(ui.get("connection").textContent, "Live 数据已验证");
  assert.equal(ui.reads(), 3);
});

test("GPU-node task and selected detail expire at the same observation boundary", async () => {
  const ui = await transitions({includeGPU: true});
  ui.showDashboard();
  const original = ui.get("dashboard-gpu-nodes-action");
  assert.equal(original.textContent, "查看 GPU 上报节点（1）");
  original.focus();
  ui.advance(1000);
  const current = ui.get("dashboard-gpu-nodes-action");
  assert.equal(current.textContent, "查看 GPU 上报节点（0）");
  assert.equal(ui.active(), current);
  current.click();
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 1");
  assert.equal(ui.get("record-node-gpu").value, "CURRENT");
  await ui.get("refresh").click();
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  ui.click("fixture-node");
  assert.ok(ui.view().includes("节点观测详情"));
  ui.advance(1000);
  assert.equal(ui.get("record-count").textContent, "匹配 0 / 1");
  assert.ok(!ui.view().includes("节点观测详情"));
  assert.equal(ui.readCount(), 2);
});

test("GPU-node filter stays narrow across refresh and is cleared at Live session invalidation", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  const action = ui.get("dashboard-gpu-nodes-action");
  assert.ok(action);
  action.focus();
  ui.repaint();
  assert.equal(ui.doc.activeElement, ui.get("dashboard-gpu-nodes-action"));
  ui.get("dashboard-gpu-nodes-action").click();
  assert.equal(ui.get("record-node-gpu").value, "CURRENT");
  assert.equal(ui.doc.activeElement, ui.get("record-node-gpu"));
  assert.equal(ui.reads(), 1);
  assert.equal(ui.referenceReads(), 0);
  const pending = ui.get("refresh").click();
  ui.resolveRead();
  await pending;
  assert.equal(ui.get("record-node-gpu").value, "CURRENT");
  assert.equal(ui.get("record-count").textContent, "匹配 1 / 1 · 显示 1–1");
  ui.replaceSession();
  await ui.get("refresh").click();
  assert.equal(ui.get("record-node-gpu").value, "ALL");
  ui.get("record-node-gpu").value = "CURRENT";
  ui.get("record-node-gpu").change();
  await ui.get("logout").click();
  assert.equal(ui.get("record-node-gpu").value, "ALL");
  assert.equal(ui.get("record-node-gpu-field").hidden, true);
  assert.equal(ui.get("record-node-gpu").disabled, true);
  assert.equal(ui.referenceReads(), 0);
  ui.selectDashboard();
  assert.equal(ui.get("dashboard-gpu-nodes-action"), null);
});

test("GPU reference panel is Live-only, explicit and clears at the next refresh or logout", async () => {
  const demo = await preview([]);
  assert.ok(!demo.gpus.includes("读取 GPU 引用"));
  assert.ok(!demo.dashboard.includes("查看本机 GPU 引用（可选）"));
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  assert.ok(!ui.view().includes("读取 GPU 引用"));
  ui.selectGPUs();
  assert.ok(ui.view().includes("尚未读取本次快照的引用"));
  assert.equal(ui.referenceReads(), 0);
  ui.setReference({ state: "MATCHED_REFERENCES", counts: {
    same_resource_plugin_references: 2, namespace_claim_references: 1,
  } });
  const pending = ui.click("读取 GPU 引用");
  assert.ok(!ui.view().includes("同资源插件引用"));
  ui.resolveRead();
  await pending;
  assert.equal(ui.referenceReads(), 1);
  assert.ok(ui.view().includes("引用已匹配"));
  assert.equal(metric(ui.view(), "同资源插件引用"), "2");
  assert.equal(metric(ui.view(), "命名空间 Claim 引用"), "1");
  await ui.get("refresh").click();
  assert.equal(ui.referenceReads(), 1);
  assert.ok(ui.view().includes("尚未读取本次快照的引用"));
  assert.ok(!ui.view().includes("同资源插件引用"));
  ui.setReference({ state: "CONFLICT" });
  await ui.click("读取 GPU 引用");
  assert.ok(ui.view().includes("证据冲突"));
  assert.ok(!ui.view().includes("同资源插件引用"));
  ui.setReference(null, 404);
  await ui.click("读取 GPU 引用");
  assert.ok(ui.view().includes("未启用或入口不可用") && ui.view().includes("current-node"));
  await ui.get("logout").click();
  assert.ok(!ui.view().includes("GPU 引用摘要") && !ui.view().includes("未启用或入口不可用"));
});

test("Live dashboard opens the reference panel without acquiring evidence, including empty inventory", async () => {
  for (const empty of [false, true]) {
    const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), (n, record) => {
      const snapshot = record("current-node");
      if (empty) snapshot.items = [];
      return snapshot;
    });
    const action = ui.get("dashboard-gpu-reference-action");
    assert.ok(action, "a verified dashboard must provide the optional shortcut");
    if (empty) assert.ok(ui.view().includes("当前未观察到节点"));
    else {
      action.focus();
      ui.repaint();
      assert.equal(ui.doc.activeElement, ui.get("dashboard-gpu-reference-action"));
    }
    ui.get("dashboard-gpu-reference-action").click();
    assert.equal(ui.get("page-title").textContent, "GPU 资源上报");
    assert.equal(ui.doc.activeElement, ui.get("gpu-reference-action"));
    assert.equal(ui.reads(), 1);
    assert.equal(ui.referenceReads(), 0);
    assert.ok(ui.view().includes("尚未读取本次快照的引用"));
    assert.ok(ui.view().includes("点击读取一次；结果在下一次自动或手动刷新、会话失效或退出时清除。"));
    if (!empty) assert.ok(ui.view().indexOf("本机 GPU 引用摘要（可选）") < ui.view().indexOf("按资源名汇总"));
    ui.setReference({ state: "MATCHED_REFERENCES", counts: {
      same_resource_plugin_references: 2, namespace_claim_references: 1,
    } });
    const pending = ui.get("gpu-reference-action").click();
    ui.resolveRead();
    await pending;
    assert.equal(ui.referenceReads(), 1);
    assert.ok(ui.view().includes("仅为本次读取结果；下一次自动或手动刷新会清除，不会自动读取引用。"));
    ui.selectDashboard();
    const old = ui.get("dashboard-gpu-reference-action");
    await ui.get("refresh").click();
    old.click();
    assert.equal(ui.get("dashboard-gpu-reference-action").textContent, "查看本机 GPU 引用（可选）");
    assert.equal(ui.referenceReads(), 1);
    ui.get("dashboard-gpu-reference-action").click();
    assert.ok(!ui.view().includes("同资源插件引用"));
    await ui.get("logout").click();
    ui.selectDashboard();
    assert.equal(ui.get("dashboard-gpu-reference-action"), null);
    assert.equal(ui.referenceReads(), 1);
  }
});

test("GPU report offers independent diagnostics with safe offline guidance and an exact return", async () => {
  const fixed = (n, record) => record("current-node");
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), fixed);
  ui.selectGPUs();
  ui.get("record-resource").value = "example.com/gpu";
  ui.get("record-resource").change();
  ui.click("example.com/gpu");
  const action = ui.get("gpu-detail-reference-action");
  assert.ok(action);
  assert.ok(ui.view().includes("独立诊断源，不绑定当前 GPU 上报"));
  action.focus();
  ui.repaint();
  assert.equal(ui.doc.activeElement, ui.get("gpu-detail-reference-action"));
  ui.get("gpu-detail-reference-action").click();
  assert.equal(ui.doc.activeElement, ui.get("gpu-reference-action"));
  assert.equal(ui.referenceReads(), 0);
  assert.equal(ui.reads(), 1);
  assert.equal(ui.get("record-resource").value, "example.com/gpu");
  assert.ok(ui.view().includes("离线物理指标与 Pod 证据（管理员）"));
  assert.equal(ui.get("gpu-offline-guide").open, false);
  ui.get("gpu-offline-guide").open = true;
  ui.get("gpu-offline-guide").toggle();
  ui.get("gpu-offline-guide-toggle").focus();
  ui.repaint();
  assert.equal(ui.get("gpu-offline-guide").open, true);
  assert.equal(ui.doc.activeElement, ui.get("gpu-offline-guide-toggle"));
  assert.ok(ui.view().includes('scripts/save-gpu-observation.sh --observe-node-nvidia --html "$reports/node-observation.html"'));
  assert.ok(ui.view().includes('scripts/save-gpu-observation.sh --observe-node-gpu --html "$reports/scoped-node-gpu.html"'));
  assert.ok(ui.view().includes("命令不使用当前页面的节点、资源名或筛选参数。"));
  const back = ui.get("gpu-reference-return");
  assert.ok(back);
  back.focus();
  ui.repaint();
  assert.equal(ui.doc.activeElement, ui.get("gpu-reference-return"));
  ui.get("gpu-reference-return").click();
  assert.equal(ui.doc.activeElement, ui.get("gpu-detail-reference-action"));
  assert.equal(ui.referenceReads(), 0);
  ui.get("gpu-detail-reference-action").click();
  ui.setReference({ state: "MATCHED_REFERENCES", counts: {
    same_resource_plugin_references: 2, namespace_claim_references: 1,
  } });
  const pending = ui.get("gpu-reference-action").click();
  assert.equal(ui.get("gpu-detail-reference-action"), null);
  assert.equal(ui.get("gpu-reference-return"), null);
  ui.resolveRead();
  await pending;
  assert.equal(ui.referenceReads(), 1);
  assert.equal(ui.get("record-resource").value, "example.com/gpu");
  assert.ok(ui.view().includes("引用已匹配"));
  assert.ok(ui.get("gpu-reference-return"), "same verified report identity may be reopened");
  assert.equal(ui.get("gpu-offline-guide").open, true, "same-session reference read retains administrator help expansion");
  ui.get("gpu-reference-return").click();
  assert.equal(ui.doc.activeElement, ui.get("gpu-detail-reference-action"));
  ui.get("gpu-detail-close").click();
  assert.equal(ui.get("gpu-reference-return"), null);
  assert.equal(ui.get("gpu-detail-reference-action"), null);
  await ui.get("logout").click();
  assert.ok(!ui.view().includes("离线物理指标与 Pod 证据（管理员）"));
  assert.equal(ui.referenceReads(), 1);

  const owner = nodeRecord("demo-only");
  const demo = await preview([owner, linkedQuantity(owner)]);
  demo.click("example.com/gpu");
  assert.ok(!demo.view().includes("独立诊断源，不绑定当前 GPU 上报"));
  assert.ok(!demo.view().includes("离线物理指标与 Pod 证据（管理员）"));
});

test("GPU diagnostic return is withdrawn for a replaced report or session", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.selectGPUs();
  ui.click("example.com/gpu");
  const action = ui.get("gpu-detail-reference-action");
  const back = ui.get("gpu-reference-return");
  assert.ok(action && back);
  const pending = ui.get("refresh").click();
  ui.resolveRead();
  await pending;
  assert.equal(ui.get("gpu-detail-reference-action"), null);
  assert.equal(ui.get("gpu-reference-return"), null);
  action.click();
  back.click();
  assert.equal(ui.referenceReads(), 0);
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
  ui.click("example.com/gpu");
  assert.ok(ui.get("gpu-reference-return"));
  ui.get("gpu-offline-guide").open = true;
  ui.get("gpu-offline-guide").toggle();
  ui.replaceSession();
  await ui.get("refresh").click();
  assert.equal(ui.get("gpu-offline-guide").open, false);
  assert.equal(ui.get("gpu-reference-return"), null);
  assert.equal(ui.get("gpu-detail-reference-action"), null);
});

test("Live GPU reference keyboard focus survives a passive repaint without reading evidence", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.selectGPUs();
  const action = ui.get("gpu-reference-action");
  action.focus();
  ui.repaint();
  assert.notEqual(ui.get("gpu-reference-action"), action, "passive repaint replaces the button");
  assert.equal(ui.doc.activeElement, ui.get("gpu-reference-action"), "keyboard focus follows the replacement");
  assert.equal(ui.reads(), 1);
  assert.equal(ui.referenceReads(), 0);
  const pending = ui.get("gpu-reference-action").click();
  ui.resolveRead();
  await pending;
  assert.equal(ui.doc.activeElement, ui.get("gpu-reference-action"), "explicit request returns focus");
  assert.equal(ui.referenceReads(), 1);
  const lastAction = ui.get("gpu-reference-action");
  await ui.get("logout").click();
  assert.equal(ui.get("gpu-reference-action"), null);
  assert.notEqual(ui.doc.activeElement, lastAction);
});

test("a GPU reference action from a replaced snapshot cannot start another read", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.selectGPUs();
  const oldAction = ui.get("gpu-reference-action");
  const pending = ui.get("refresh").click();
  ui.resolveRead();
  await pending;
  assert.equal(ui.reads(), 2);
  await oldAction.click();
  assert.equal(ui.reads(), 2);
  assert.equal(ui.referenceReads(), 0);
});

test("Live login form prevents native submission, clears credentials and serializes retries", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  await ui.get("logout").click();
  const submit = () => {
    let prevented = false;
    const pending = ui.get("login-form").submit({ preventDefault() { prevented = true; } });
    assert.equal(prevented, true);
    return pending;
  };
  ui.get("username").value = "fixture-admin";
  ui.get("password").value = "wrong-password";
  ui.failLogin(401);
  await submit();
  assert.equal(ui.get("password").value, "");
  assert.match(ui.get("connection").textContent, /用户名或密码不正确/);
  assert.equal(ui.get("login").disabled, false);
  assert.ok(!ui.view().includes("current-node"));
  const before = ui.sessionReads();
  ui.tick();
  assert.equal(ui.sessionReads(), before, "failed login remains stable until explicit retry");
  ui.failLogin(429);
  ui.get("password").value = "rate-limited-password";
  await submit();
  assert.match(ui.get("connection").textContent, /请求过于频繁/);
  assert.equal(ui.get("password").value, "");
  ui.failLogin(0);
  ui.get("password").value = "fixture-password";
  const pending = submit();
  assert.equal(ui.get("password").value, "");
  assert.equal(ui.get("login").disabled, true);
  assert.equal(ui.get("username").disabled, true);
  assert.equal(ui.get("password").disabled, true);
  await submit();
  assert.deepEqual(ui.loginAttempts(), [
    { username: "fixture-admin", password: "wrong-password" },
    { username: "fixture-admin", password: "rate-limited-password" },
    { username: "fixture-admin", password: "fixture-password" },
  ]);
  ui.resolveRead();
  await pending;
  assert.equal(ui.get("connection").textContent, "Live 数据已验证");
  assert.equal(ui.get("login").disabled, false);
  assert.equal(ui.get("password").value, "");
});

test("Live first entry and expired session guide login and stop anonymous background requests", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), undefined, false);
  assert.match(ui.get("connection").textContent, /未登录或会话已过期，请登录/);
  assert.ok(ui.view().some(value => value.includes("未登录或会话已过期") && value.includes("没有模拟数据回退")));
  assert.equal(ui.reads(), 0);
  assert.equal(ui.sessionReads(), 1);
  ui.hide();
  ui.show();
  assert.match(ui.get("connection").textContent, /未登录或会话已过期，请登录/);
  ui.tick();
  assert.equal(ui.sessionReads(), 1);
  ui.get("username").value = "fixture-admin";
  ui.get("password").value = "fixture-password";
  await ui.get("login-form").submit({ preventDefault() {} });
  assert.equal(ui.get("connection").textContent, "Live 数据已验证");
  assert.ok(ui.view().includes("current-node"));
  // Session expiry at the second fence must discard the newly fetched data.
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  ui.expireSession();
  ui.resolveRead();
  await pending;
  assert.match(ui.get("connection").textContent, /未登录或会话已过期，请登录/);
  assert.ok(!ui.view().includes("current-node") && !ui.view().includes("invalidated-node"));
  const expired = ui.sessionReads();
  ui.tick();
  assert.equal(ui.sessionReads(), expired);
  await ui.get("refresh").click();
  assert.equal(ui.sessionReads(), expired + 1, "explicit refresh still rechecks session");
});

test("Live recovery panel offers the appropriate safe action without creating a new auth path", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), undefined, false);
  assert.ok(ui.view().includes("登录后查看资源"));
  await ui.click("前往登录");
  assert.equal(ui.doc.activeElement, ui.get("username"));
  assert.equal(ui.sessionReads(), 1);
  assert.equal(ui.reads(), 0);
  ui.get("username").value = "fixture-admin";
  ui.get("password").value = "wrong";
  ui.failLogin(401);
  await ui.get("login-form").submit({ preventDefault() {} });
  assert.ok(ui.view().includes("检查登录凭据"));
  await ui.click("返回登录");
  assert.equal(ui.doc.activeElement, ui.get("password"));
  assert.equal(ui.get("password").value, "");
  assert.equal(ui.loginAttempts().length, 1);
  ui.failLogin(429);
  ui.get("password").value = "rate-limited";
  await ui.get("login-form").submit({ preventDefault() {} });
  assert.ok(ui.view().includes("请稍后再试"));
  assert.ok(!ui.view().includes("重新读取"));
  ui.failLogin(0);
  ui.failObservation(502);
  ui.get("password").value = "fixture-password";
  await ui.get("login-form").submit({ preventDefault() {} });
  assert.ok(ui.view().includes("数据读取未完成"));
  assert.ok(ui.view().some(value => value.includes("Node 读取权限")));
  assert.ok(!ui.view().includes("current-node"));
  ui.failObservation(0);
  const recovery = ui.click("重新读取");
  ui.resolveRead();
  await recovery;
  assert.equal(ui.get("connection").textContent, "Live 数据已验证");
  assert.ok(ui.view().includes("invalidated-node"));
  assert.ok(!ui.view().includes("重新读取"));
});

test("Live connection checks distinguish session, source failure, empty success and invalidation", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }),
    (_, record) => ({ ...record("current-node"), items: [] }), false);
  function checks(session, source) {
    assert.equal(ui.get("session-check").textContent, session);
    assert.equal(ui.get("node-source-check").textContent, source);
  }
  checks("需登录", "未确认");
  assert.equal(ui.get("session-check").className, "connection-step-state waiting");
  assert.ok(!ui.view().includes("-check-node-source"), "anonymous state is not a source diagnosis");
  ui.failObservation(502, { code: "OBSERVATION_SOURCE_FAILED", reason_code: "SOURCE_PERMISSION", message: "PRIVATE_UPSTREAM" });
  ui.get("username").value = "fixture-admin";
  ui.get("password").value = "fixture-password";
  await ui.get("login-form").submit({ preventDefault() {} });
  checks("已校验", "读取失败");
  assert.equal(ui.get("session-check").className, "connection-step-state verified");
  assert.equal(ui.get("node-source-check").className, "connection-step-state error");
  assert.ok(ui.view().includes("SOURCE_PERMISSION") && ui.view().includes("-check-node-source"));
  assert.ok(!ui.view().includes("PRIVATE_UPSTREAM"));
  ui.failObservation(0);
  const pending = ui.click("重新读取");
  checks("验证中", "待验证");
  ui.resolveRead();
  await pending;
  checks("已校验", "读取成功 · 空清单");
  assert.ok(!ui.view().includes("-check-node-source"));
  assert.equal(ui.loginAttempts().length, 1);
  ui.hide();
  checks("未确认", "未确认");
  ui.show();
  for (let i = 0; i < 64 && ui.get("connection").textContent !== "Live 数据已验证"; i++) await Promise.resolve();
  checks("已校验", "读取成功 · 空清单");
  await ui.get("logout").click();
  checks("需登录", "未确认");
  assert.ok(!ui.view().includes("SOURCE_PERMISSION"));
});

test("Live session fence failures never diagnose the Node source", async () => {
  const failures = [
    ["first fence HTTP 503", "first", () => ({ ok: false, status: 503 })],
    ["first fence transport timeout", "first", () => { throw new Error("PRIVATE_SESSION_ERROR"); }],
    ["first fence malformed JSON", "first", () => ({ ok: true, json: async () => { throw new Error("PRIVATE_SESSION_ERROR"); } })],
    ["first fence invalid identity", "first", () => ({ ok: true, json: async () => ({ authenticated: true, project_id: "project-a" }) })],
    ["second fence HTTP 503 with source diagnosis", "second-source", () => ({ ok: false, status: 503 })],
    ["second fence malformed JSON after valid data", "second", () => ({ ok: true, json: async () => { throw new Error("PRIVATE_SESSION_ERROR"); } })],
  ];
  for (const [name, phase, failure] of failures) {
    const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), (_, record) => record("current-node"));
    ui.selectClusters();
    query(ui, "current-node");
    ui.click("current-node");
    if (phase === "first") ui.failSession(failure);
    if (phase === "second-source") ui.failObservation(502, { code: "OBSERVATION_SOURCE_FAILED", reason_code: "SOURCE_PERMISSION" });
    const pending = ui.get("refresh").click();
    if (phase !== "first") {
      for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
      assert.equal(ui.reads(), 2, name);
      ui.failSession(failure);
      ui.resolveRead();
    }
    await pending;
    assert.equal(ui.reads(), phase === "first" ? 1 : 2, name);
    assert.ok(ui.view().includes("Console 会话未确认"), name);
    assert.ok(!ui.view().includes("-check-node-source") && !ui.view().includes("SOURCE_PERMISSION"), name);
    assert.ok(!ui.view().includes("PRIVATE_SESSION_ERROR") && !ui.view().includes("current-node"), name);
    assert.equal(ui.get("session-check").textContent, "未确认", name);
    assert.equal(ui.get("node-source-check").textContent, "未确认", name);
    assert.equal(ui.get("record-query").value, "", name);
    assert.equal(ui.get("refresh").disabled, false, name);
    ui.failSession();
    ui.failObservation(0);
    ui.resolveRead();
    await ui.click("重新读取");
    assert.equal(ui.get("connection").textContent, "Live 数据已验证", name);
    assert.ok(ui.view().includes("current-node") && !ui.view().includes("节点观测详情"), name);
  }
});

test("Live response limit guidance requires the same session and never suggests Node preflight", async () => {
  for (const replaceSession of [false, true]) {
    const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
    ui.selectClusters();
    ui.failObservation(502, { code: "OBSERVATION_TOO_LARGE", message: "PRIVATE_UPSTREAM" });
    const pending = ui.get("refresh").click();
    for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
    assert.equal(ui.reads(), 2);
    if (replaceSession) ui.replaceSession();
    ui.resolveRead();
    await pending;
    assert.ok(ui.view().includes(replaceSession ? "Console 会话未确认" : "清单超过 Console 显示上限"));
    assert.equal(ui.get("session-check").textContent, replaceSession ? "未确认" : "已校验");
    assert.equal(ui.get("node-source-check").textContent, replaceSession ? "未确认" : "清单超限");
    assert.ok(!ui.view().includes("-check-node-source") && !ui.view().includes("PRIVATE_UPSTREAM"));
    assert.ok(!ui.view().includes("current-node"));
    if (!replaceSession) assert.ok(ui.view().some(value => value.includes("-gpu-resources")));
    ui.failObservation(0);
    await ui.click("重新读取");
    assert.equal(ui.get("connection").textContent, "Live 数据已验证");
    assert.equal(ui.get("node-source-check").textContent, "读取成功");
  }
});

test("Live recovery displays only allowlisted source diagnoses and never raw error text", async () => {
  for (const [reason, title, code, status = 502] of [
    ["SOURCE_CREDENTIALS", "集群凭据文件异常"],
    ["SOURCE_AUTHENTICATION", "Kubernetes 身份验证失败"],
    ["SOURCE_PERMISSION", "Kubernetes 读取权限不足"],
    ["SOURCE_UNAVAILABLE", "Kubernetes API 暂不可用"],
    ["SOURCE_INVALID", "观察证据无法验证"],
    ["__proto__", "数据读取未完成"],
    ["SOURCE_PERMISSION", "数据读取未完成", "OTHER_ERROR"],
    ["SOURCE_PERMISSION", "数据读取未完成", undefined, 403],
  ]) {
    const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), undefined, false);
    ui.failObservation(status, { code: code ?? "OBSERVATION_SOURCE_FAILED", reason_code: reason, message: "PRIVATE_TOKEN_AND_ENDPOINT" });
    ui.get("username").value = "admin";
    ui.get("password").value = "fixture-password";
    await ui.get("login-form").submit({ preventDefault() {} });
    assert.ok(ui.view().includes(title), reason + " / " + status);
    const typed = title !== "数据读取未完成";
    assert.equal(ui.get("session-check").textContent, typed ? "已校验" : "未确认");
    assert.equal(ui.get("node-source-check").textContent, typed ? "读取失败" : "未确认");
    assert.equal(ui.view().includes(reason), typed);
    assert.ok(ui.view().includes("-check-node-source"));
    assert.ok(!ui.view().some(value => value.includes("PRIVATE_TOKEN_AND_ENDPOINT") || value.includes("current-node")));
    assert.ok(ui.view().includes("重新读取"));
    assert.match(ui.get("connection").textContent, /Live 数据读取或验证失败/);
    ui.failObservation(0);
    ui.resolveRead();
    await ui.click("重新读取");
    assert.equal(ui.get("connection").textContent, "Live 数据已验证");
    assert.ok(!ui.view().includes(title));
  }
});

test("Live rejected login never automatically restores an older session or loses retry guidance", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.failLogin(401);
  ui.get("username").value = "fixture-admin";
  ui.get("password").value = "wrong-password";
  await ui.get("login-form").submit({ preventDefault() {} });
  assert.match(ui.get("connection").textContent, /用户名或密码不正确/);
  assert.ok(!ui.view().includes("current-node"));
  const reads = ui.sessionReads();
  ui.hide();
  ui.show();
  ui.tick();
  assert.match(ui.get("connection").textContent, /用户名或密码不正确/);
  assert.equal(ui.sessionReads(), reads);
  assert.ok(!ui.view().includes("current-node"));
  ui.resolveRead();
  await ui.get("refresh").click();
  assert.equal(ui.get("connection").textContent, "Live 数据已验证");
  assert.ok(ui.view().includes("invalidated-node"));
});

test("Live successful login followed by observation denial is not reported as bad credentials", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), undefined, false);
  ui.failObservation(502);
  ui.get("username").value = "fixture-admin";
  ui.get("password").value = "fixture-password";
  await ui.get("login-form").submit({ preventDefault() {} });
  assert.match(ui.get("connection").textContent, /数据读取或验证失败，请刷新重试/);
  assert.ok(ui.view().some(value => value.includes("数据读取或验证失败") && value.includes("没有模拟数据回退")));
  assert.ok(!ui.view().includes("current-node"));
  ui.failObservation(0);
  ui.resolveRead();
  ui.tick();
  for (let i = 0; i < 64 && ui.get("connection").textContent !== "Live 数据已验证"; i++) await Promise.resolve();
  assert.equal(ui.get("connection").textContent, "Live 数据已验证", "upstream read errors remain eligible for background recovery");
  assert.ok(ui.view().includes("invalidated-node"));
});

test("Live periodic refresh leaves credential fields editable without submitting or retaining old data", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.get("username").value = "draft-admin";
  ui.get("password").value = "draft";
  ui.tick();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  assert.equal(ui.get("username").disabled, false);
  assert.equal(ui.get("password").disabled, false);
  assert.equal(ui.get("login").disabled, true);
  assert.equal(ui.get("logout").disabled, true);
  assert.equal(ui.get("refresh").disabled, true);
  assert.ok(!ui.view().includes("current-node"));
  ui.get("password").value += "-edited";
  // Even a programmatically dispatched submit cannot race the read.
  await ui.get("login-form").submit({ preventDefault() {} });
  assert.deepEqual(ui.loginAttempts(), []);
  ui.resolveRead();
  for (let i = 0; i < 64 && ui.get("login").disabled; i++) await Promise.resolve();
  assert.equal(ui.get("login").disabled, false);
  assert.equal(ui.get("username").value, "draft-admin");
  assert.equal(ui.get("password").value, "draft-edited");
  assert.ok(ui.view().includes("invalidated-node"));
  ui.hide();
  assert.equal(ui.get("password").value, "");
  assert.ok(!ui.view().includes("invalidated-node"));
});

test("Live logout clears an unsubmitted password even when the logout request fails", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.get("password").value = "unsubmitted-draft";
  ui.failLogout();
  const pending = ui.get("logout").click();
  assert.equal(ui.get("password").value, "");
  assert.equal(ui.get("password").disabled, true);
  await pending;
  assert.match(ui.get("connection").textContent, /退出未确认/);
  assert.equal(ui.get("password").disabled, false);
  assert.equal(ui.get("password").value, "");
  assert.ok(!ui.view().includes("current-node"));
  assert.ok(ui.view().includes("确认退出登录"));
  const before = ui.reads();
  ui.failLogout(false);
  await ui.click("重试退出");
  assert.equal(ui.get("connection").textContent, "已退出登录");
  assert.ok(ui.view().includes("前往登录"));
  assert.equal(ui.reads(), before, "logout recovery must not read new observations");
});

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

test("Live GPU explorer refreshes same-owner evidence and invalidates replacement and logout", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.click("current-node");
  ui.click("example.com/gpu");
  assert.ok(ui.view().includes("GPU 资源上报详情") && ui.view().includes("查看所属节点"));
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  assert.ok(!ui.view().includes("GPU 资源上报详情") && !ui.view().includes("uid-current-node"));
  ui.resolveRead();
  await pending;
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
  assert.ok(ui.view().includes("uid-invalidated-node"));
  await ui.get("refresh").click();
  ui.click("example.com/gpu");
  await ui.get("refresh").click();
  assert.ok(ui.view().includes("GPU 资源上报详情") && ui.view().includes("uid-current-node"));
  await ui.get("logout").click();
  assert.ok(!ui.view().includes("GPU 资源上报详情") && !ui.view().includes("uid-current-node"));
});


test("Live periodic refresh follows the verified Node to its new page, never rendering old rows while pending", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), (n, record) => {
    const base = record("current-node");
    const extra = Array.from({length: 50}, (_, i) => record("other-" + i).items).flat();
    return {...base, items: n === 1 ? [...base.items, ...extra] : [...extra, ...base.items]};
  });
  ui.selectClusters();
  ui.click("current-node");
  assert.ok(ui.view().includes("节点观测详情"));
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 51 · 显示 1–50");
  ui.tick();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  assert.ok(!ui.view().includes("current-node") && !ui.view().includes("节点观测详情"));
  ui.resolveRead();
  for (let i = 0; i < 64 && ui.get("record-count").textContent === "正在读取…"; i++) await Promise.resolve();
  assert.equal(ui.get("record-count").textContent, "匹配 51 / 51 · 显示 51–51");
  assert.ok(ui.view().includes("节点观测详情") && ui.view().includes("uid-current-node"));
  await ui.get("logout").click();
  assert.ok(!ui.view().includes("节点观测详情") && !ui.view().includes("current-node"));
});


test("Live exact resource choices are withdrawn during verification and cleared on hidden session and logout", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  ui.click("current-node");
  ui.click("example.com/gpu");
  ui.click("查看差异记录");
  resourceFilter(ui, "example.com/gpu");
  assert.equal(ui.get("record-comparison").value, "LOWER");
  assert.equal(ui.get("record-resource").value, "example.com/gpu");
  assert.deepEqual(resourceOptions(ui), ["", "example.com/gpu"]);
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  assert.equal(ui.get("record-resource").disabled, true);
  assert.equal(ui.get("record-comparison").disabled, true);
  assert.equal(ui.get("record-comparison").value, "ALL");
  assert.ok(!ui.view().includes("GPU 上报数量核对"));
  assert.deepEqual(resourceOptions(ui), [""]);
  assert.ok(!ui.view().includes("example.com/gpu"));
  ui.resolveRead();
  await pending;
  assert.equal(ui.get("record-resource").disabled, false);
  assert.equal(ui.get("record-resource").value, "example.com/gpu");
  assert.equal(ui.get("record-comparison").value, "LOWER");
  ui.hide();
  assert.equal(ui.get("record-comparison-field").hidden, true);
  assert.equal(ui.get("record-resource-field").hidden, true);
  assert.deepEqual(resourceOptions(ui), [""]);
  ui.show();
  for (let i = 0; i < 64 && ui.get("record-resource").disabled; i++) await Promise.resolve();
  assert.equal(ui.get("record-resource").value, "");
  resourceFilter(ui, "example.com/gpu");
  assert.equal(ui.get("record-comparison").value, "ALL");
  ui.click("查看差异记录");
  await ui.get("logout").click();
  assert.equal(ui.get("record-comparison").value, "ALL");
  assert.ok(!ui.view().includes("GPU 上报数量核对"));
  assert.equal(ui.get("record-resource").value, "");
  assert.deepEqual(resourceOptions(ui), [""]);
});



test("Live replacement before a refresh cannot inherit previous session search or Node detail", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), (_, record) => record("current-node"));
  ui.selectClusters();
  query(ui, "current-node");
  statusFilter(ui, "AVAILABLE");
  ui.click("current-node");
  assert.ok(ui.view().includes("节点观测详情"));
  ui.replaceSession();
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  assert.equal(ui.get("record-query").value, "", "withdraw previous session search during the new read");
  assert.equal(ui.get("record-status").value, "ALL");
  assert.ok(!ui.view().includes("current-node"));
  ui.resolveRead();
  await pending;
  assert.equal(ui.get("connection").textContent, "Live 数据已验证");
  assert.ok(ui.view().includes("current-node"));
  assert.ok(!ui.view().includes("节点观测详情"), "same-owner identity is not a session boundary");
});

test("Live replacement before a refresh discards exact GPU filter and selected report even for the same project", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), (_, record) => record("current-node"));
  ui.click("current-node");
  ui.click("example.com/gpu");
  ui.click("查看差异记录");
  assert.equal(ui.get("record-comparison").value, "LOWER");
  ui.click("example.com/gpu");
  resourceFilter(ui, "example.com/gpu");
  query(ui, "example.com/gpu");
  assert.ok(ui.view().includes("GPU 资源上报详情"));
  ui.replaceSession();
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  ui.resolveRead();
  await pending;
  assert.equal(ui.get("record-resource").value, "");
  assert.equal(ui.get("record-comparison").value, "ALL");
  assert.equal(ui.get("record-query").value, "");
  assert.equal(ui.get("connection").textContent, "Live 数据已验证");
  assert.ok(ui.view().includes("example.com/gpu"));
  assert.ok(!ui.view().includes("GPU 资源上报详情"));
});

test("Live mid-read session replacement still fails closed and only a new verified read restores data", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }), (_, record) => record("current-node"));
  ui.selectClusters();
  query(ui, "current-node");
  ui.click("current-node");
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  ui.replaceSession();
  ui.resolveRead();
  await pending;
  assert.match(ui.get("connection").textContent, /读取或验证失败/);
  assert.equal(ui.get("session-check").textContent, "未确认");
  assert.equal(ui.get("node-source-check").textContent, "未确认");
  assert.ok(ui.view().includes("Console 会话未确认"));
  assert.ok(!ui.view().includes("-check-node-source"));
  assert.equal(ui.get("record-query").value, "");
  assert.ok(!ui.view().includes("current-node") && !ui.view().includes("节点观测详情"));
  await ui.get("refresh").click();
  assert.equal(ui.get("connection").textContent, "Live 数据已验证");
  assert.ok(ui.view().includes("current-node") && !ui.view().includes("节点观测详情"));
});


test("Live stalled observation expires without keeping the Console locked or restoring old data", async () => {
  const ui = await liveLifecycle(ctx => vm.runInNewContext(app, ctx, { filename: "app.js" }));
  assert.ok(ui.view().includes("current-node"));
  const pending = ui.get("refresh").click();
  for (let i = 0; i < 32 && ui.reads() < 2; i++) await Promise.resolve();
  assert.equal(ui.reads(), 2);
  assert.ok(!ui.view().includes("current-node"));
  assert.equal(ui.get("logout").disabled, true);
  ui.expireRead();
  await pending;
  assert.equal(ui.get("logout").disabled, false);
  assert.equal(ui.get("refresh").disabled, false);
  assert.ok(ui.view().includes("重新读取"));
  assert.ok(!ui.view().includes("current-node"));
  // Only a fresh, fully fenced read can restore data.
  await ui.get("refresh").click();
  assert.equal(ui.reads(), 3);
  assert.ok(ui.view().includes("current-node"));
  ui.resolveRead();
  assert.ok(!ui.view().includes("invalidated-node"));
});
