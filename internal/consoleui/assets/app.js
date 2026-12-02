"use strict";

// Standalone, dependency-free product-preview UI. The production React
// console will reuse the same observation wire contract, not this demo server.
const $ = (id) => document.getElementById(id);
const liveMode = document.body?.dataset?.mode === "live";
const state = { page: "dashboard", items: [], generatedAt: "", loaded: false, failed: false };
let freshnessTimer = null;
const recordPageSize = 50;
// Only local presentation choices. Never send filters to the API or persist
// them in a URL, browser storage, or across a failed/hidden Live session.
const recordFilters = { clusters: newRecordFilter(), gpus: newRecordFilter() };

function newRecordFilter() {
  return { query: "", status: "ALL", page: 0 };
}

function activeRecordFilter() {
  return Object.hasOwn(recordFilters, state.page) ? recordFilters[state.page] : null;
}

function resetRecordFilters() {
  for (const page of Object.keys(recordFilters)) recordFilters[page] = newRecordFilter();
}
const pages = {
  dashboard: ["Dashboard", "资源总览", "从可信来源和观察时间理解集群与 GPU 资源。"],
  clusters: ["Clusters", "集群与节点", "查看节点 Ready、UID、状态原因和观察时间。"],
  gpus: ["GPUs", "GPU 资源上报", "仅展示节点上报的 capacity 与 allocatable；不计算空闲 GPU。"],
};
const statusNames = {
  AVAILABLE: "正常",
  DEGRADED: "需关注",
  UNAVAILABLE: "不可用",
  UNKNOWN: "未验证",
  STALE: "观察过期",
};
const statusValues = new Set(Object.keys(statusNames));
const reasonMessages = {
  NODE_UNSCHEDULABLE: "节点已标记不可调度；检查维护计划。",
  NODE_TERMINATING: "节点正在删除；确认替换计划。",
  NODE_NOT_READY: "节点 Ready=False；检查 kubelet 与节点健康。",
  NODE_READY_UNKNOWN: "节点 Ready=Unknown；检查心跳及控制面通信。",
  NODE_READY_MISSING: "缺少 Ready 条件；检查节点状态上报。",
  READY_CONDITION_CONFLICT: "Ready 条件冲突；检查 Node.status。",
  SOURCE_REPORTED_UNKNOWN: "来源未确认状态；检查源记录。",
  CONDITION_INVALID: "来源状态无效；检查源记录。",
  OBSERVATION_INVALID: "观察记录无效；检查时间及来源。",
  OBSERVATION_IN_FUTURE: "观察时间晚于当前时间；检查时钟。",
  OBSERVATION_EXPIRED: "观察已过期；刷新以获取最新状态。",
  NODE_ALLOCATABLE_NOT_FREE_CAPACITY: "仅上报资源总量；不能确认空闲或物理设备状态。",
};

function node(tag, className, text) {
  const element = document.createElement(tag);
  if (className) element.className = className;
  if (text !== undefined && text !== null) element.textContent = String(text);
  return element;
}

function clear(element) {
  element.replaceChildren();
}

function timeLabel(value) {
  if (!value || Number.isNaN(Date.parse(value))) return "无有效时间";
  return new Date(value).toLocaleString("zh-CN", { hour12: false });
}

function observationFreshness(item, now) {
  if (!item || !statusValues.has(item.status)) return "UNKNOWN";
  const observed = Date.parse(item.observed_at);
  const expires = Date.parse(item.expires_at);
  if (!Number.isFinite(observed) || !Number.isFinite(expires) || expires <= observed) return "UNKNOWN";
  if (item.status === "STALE" || now >= expires) return "STALE";
  if (now < observed) return "UNKNOWN";
  return "CURRENT";
}

function effectiveStatus(item) {
  const freshness = observationFreshness(item, Date.now());
  if (freshness !== "CURRENT") return freshness;
  // A Node-reported resource counter never proves physical availability.
  if (item.resource?.kind === "NodeGPUResource") return "UNKNOWN";
  return item.status;
}

function pill(item) {
  const status = effectiveStatus(item);
  return node("span", "pill " + status, statusNames[status]);
}

// Evidence is rendered as text only. Never derive an owning Node UID from
// a GPU resource name or from resource.uid (which is not a Node identity).
function evidenceValue(value) {
  return typeof value === "string" && value.trim() ? value : "未上报";
}

function evidenceField(label, value) {
  const field = node("div", "evidence-field");
  field.append(node("span", "evidence-label", label));
  field.append(node("span", "mono evidence-value", evidenceValue(value)));
  return field;
}

function identityEvidence(item) {
  const box = node("div", "evidence-stack");
  if (item.resource?.kind === "NodeGPUResource") {
    box.append(evidenceField("集群", item.resource?.cluster_id));
    box.append(evidenceField("所属 Node UID（非设备 UID）", item.resource?.node_uid));
  } else {
    box.append(evidenceField("Node UID", item.resource?.uid));
  }
  box.append(evidenceField("resourceVersion", item.resource?.resource_version));
  box.append(evidenceField("来源版本", item.source_revision));
  box.append(evidenceField("来源", item.source));
  box.append(evidenceField("项目", item.project_id));
  return box;
}

function rawTime(value) {
  return typeof value === "string" && Number.isFinite(Date.parse(value)) ? value : "无有效时间";
}

function observationWindow(item) {
  const box = node("div", "evidence-stack");
  box.append(evidenceField("观察开始（原始时间）", rawTime(item.observed_at)));
  box.append(evidenceField("有效截止（原始时间）", rawTime(item.expires_at)));
  return box;
}

function diagnosticText(item) {
  const freshness = observationFreshness(item, Date.now());
  // Local expiry is a presentation-time conclusion, not a new source fact.
  if (freshness === "STALE") return reasonMessages.OBSERVATION_EXPIRED;
  if (freshness !== "CURRENT") return "观察时间未验证；检查时钟与来源。";
  if (item.resource?.kind === "NodeGPUResource") return reasonMessages.NODE_ALLOCATABLE_NOT_FREE_CAPACITY;
  const code = item.reason_code;
  if (typeof code === "string" && code) {
    return Object.hasOwn(reasonMessages, code) ? reasonMessages[code] : "来源返回未识别的诊断码；请检查源记录。";
  }
  if (item.status === "AVAILABLE") return "来源报告节点 Ready；不证明 GPU 可用。";
  if (item.status === "UNKNOWN") return reasonMessages.SOURCE_REPORTED_UNKNOWN;
  return "缺少诊断码；请检查源记录。";
}

function diagnosticCell(item) {
  const box = node("div", "diagnostic-stack");
  box.append(node("div", "diagnostic-text", diagnosticText(item)));
  box.append(evidenceField("源诊断码", item.reason_code));
  return box;
}

function metric(title, value, hint) {
  const card = node("article", "metric-card");
  card.append(node("div", "metric-label", title));
  card.append(node("div", "metric-value", value));
  card.append(node("div", "metric-hint", hint));
  return card;
}

function panel(title, subtitle, labels, rows, emptyText = "没有可显示的观察记录") {
  const box = node("section", "panel");
  const header = node("div", "panel-head");
  header.append(node("h2", "", title));
  header.append(node("span", "", subtitle));
  box.append(header);
  const wrap = node("div", "table-wrap");
  const table = node("table");
  const thead = node("thead");
  const tr = node("tr");
  for (const label of labels) tr.append(node("th", "", label));
  thead.append(tr);
  table.append(thead);
  const tbody = node("tbody");
  for (const row of rows) {
    const line = node("tr");
    for (const cell of row) {
      const td = node("td");
      if (typeof cell === "string" || typeof cell === "number") {
        td.textContent = String(cell);
      } else if (cell instanceof Node) {
        td.append(cell);
      }
      line.append(td);
    }
    tbody.append(line);
  }
  table.append(tbody);
  wrap.append(table);
  box.append(wrap);
  if (rows.length === 0) box.append(node("div", "empty-state", emptyText));
  return box;
}

function note(text) {
  return node("p", "note", text);
}

function clusterItems() {
  return state.items.filter((item) => item.resource?.kind === "Node");
}

function gpuItems() {
  return state.items.filter((item) => item.resource?.kind === "NodeGPUResource");
}

function reportedQuantity(item, key) {
  const value = item.reported_quantity?.[key];
  return typeof value === "string" && /^[0-9]+$/.test(value) ? value : null;
}

function reportedResourceName(item) {
  const name = item.reported_quantity?.resource_name;
  return typeof name === "string" && /^[A-Za-z0-9.-]+\/[A-Za-z0-9._-]+$/.test(name) ? name : null;
}

function groupReported(items) {
  const groups = new Map();
  for (const item of items) {
    const name = reportedResourceName(item);
    if (!groups.has(name)) groups.set(name, []);
    groups.get(name).push(item);
  }
  return groups;
}

// Only combine counters with the exact same extended resource name. A
// Node-reported whole GPU, MIG slice and another accelerator are not one unit.
function sumReported(items, key, now) {
  if (items.length === 0) return "未上报";
  if (!reportedResourceName(items[0]) ||
      items.some(item => reportedResourceName(item) !== reportedResourceName(items[0]))) return "数据不完整";
  const freshness = items.map(item => observationFreshness(item, now));
  if (freshness.includes("STALE")) return "观察过期";
  if (freshness.some(value => value !== "CURRENT")) return "时间未验证";
  let sum = 0n;
  for (const item of items) {
    const value = reportedQuantity(item, key);
    if (value === null) return "数据不完整";
    sum += BigInt(value);
  }
  return sum.toString();
}

function aggregateReported(groups, key, now) {
  if (groups.size === 0) return "未上报";
  if (groups.has(null)) return "数据不完整";
  if (groups.size > 1) return "按资源名查看";
  return sumReported(groups.values().next().value, key, now);
}

function reportedGroupRows(groups, now) {
  return [...groups].sort(([a], [b]) => {
    if (a === b) return 0;
    if (a === null) return 1;
    if (b === null) return -1;
    return a < b ? -1 : 1;
  }).map(([name, items]) => [
    node("strong", "name", name ?? "资源名缺失或无效"),
    items.length,
    sumReported(items, "capacity", now),
    sumReported(items, "allocatable", now),
  ]);
}

function renderReportedGroups(root, groups, now) {
  if (groups.size > 1 || groups.has(null)) {
    root.append(panel("按资源名汇总", "不同资源单位不相加 · 过期或无效记录不计为当前总量",
      ["扩展资源名", "上报记录数", "Capacity", "Allocatable"], reportedGroupRows(groups, now)));
  }
}

function syncRecordControls() {
  const filter = activeRecordFilter();
  $("record-filter").hidden = !filter || state.failed;
  // Avoid rewriting the unchanged input value: the toolbar is outside the
  // re-rendered data section, so typing and focus survive ordinary refresh.
  const query = filter?.query ?? "";
  const status = filter?.status ?? "ALL";
  if ($("record-query").value !== query) $("record-query").value = query;
  if ($("record-status").value !== status) $("record-status").value = status;
  $("record-prev").disabled = true;
  $("record-next").disabled = true;
  $("record-count").textContent = state.loaded && !state.failed ? "" : "正在读取…";
  if (state.failed || !filter) $("record-count").textContent = "";
}

function recordMatches(item, filter) {
  const status = effectiveStatus(item);
  if (filter.status === "ATTENTION" && status === "AVAILABLE") return false;
  if (filter.status !== "ALL" && filter.status !== "ATTENTION" && status !== filter.status) return false;
  const query = filter.query.trim().toLowerCase();
  if (!query) return true;
  const resource = item.resource;
  const fields = [
    resource?.name, resource?.cluster_id, item.project_id,
    resource?.kind === "NodeGPUResource" ? resource.node_uid : resource?.uid,
    item.reported_quantity?.resource_name, item.reason_code,
    resource?.resource_version, item.source_revision,
  ];
  return fields.some(value => typeof value === "string" && value.toLowerCase().includes(query));
}

function recordPage(items) {
  const filter = activeRecordFilter();
  const matched = items.filter(item => recordMatches(item, filter));
  const lastPage = Math.max(0, Math.ceil(matched.length / recordPageSize) - 1);
  filter.page = Math.max(0, Math.min(lastPage, filter.page));
  const start = filter.page * recordPageSize;
  const end = Math.min(start + recordPageSize, matched.length);
  $("record-count").textContent = "匹配 " + matched.length + " / " + items.length +
    (matched.length ? " · 显示 " + (start + 1) + "–" + end : "");
  $("record-prev").disabled = filter.page === 0;
  $("record-next").disabled = filter.page === lastPage;
  return {
    items: matched.slice(start, end),
    emptyText: matched.length === 0 && items.length > 0 ? "没有符合筛选条件的记录" : "没有可显示的观察记录",
  };
}

function changeRecordFilter(update) {
  const filter = activeRecordFilter();
  if (!filter || state.failed) return;
  update(filter);
  renderTimed();
}

function nodeRows(items) {
  return items.map((item) => [
    node("strong", "name", item.resource?.name ?? "未知节点"),
    node("span", "mono", item.resource?.cluster_id ?? "—"),
    identityEvidence(item),
    pill(item),
    diagnosticCell(item),
    observationWindow(item),
  ]);
}

function renderDashboard(root) {
  const nodes = clusterItems();
  const groups = groupReported(gpuItems());
  const now = Date.now();
  const cards = node("div", "card-grid");
  cards.append(metric(liveMode ? "已观察集群" : "纳管集群（演示）", new Set(nodes.map((item) => item.resource?.cluster_id)).size,
    liveMode ? "仅当前授权项目的观察结果" : "集群连接未实际建立"));
  cards.append(metric("节点上报数量", nodes.length, "包含正常与异常节点"));
  cards.append(metric("GPU 资源上报容量", aggregateReported(groups, "capacity", now),
    "来自 Node.status.capacity · 不同资源名不相加；详情见 GPUs"));
  root.append(cards);
  renderReportedGroups(root, groups, now);
  const source = liveMode ? "观察来源：Kubernetes Node.status" : "观察来源：synthetic/demo";
  const preview = nodes.length > recordPageSize ? " · 显示前 " + recordPageSize + " / " + nodes.length + " 条，完整明细见 Clusters" : "";
  root.append(panel("节点状态", source + preview, ["节点", "集群", "身份与来源", "状态", "诊断", "观察窗口"], nodeRows(nodes.slice(0, recordPageSize))));
  root.append(note("注意：节点的 allocatable 是 Kubernetes 声明的可分配资源总量，不代表当前空闲 GPU；GPU 物理 UID、占用和释放状态需要独立证据。"));
}

function renderClusters(root) {
  const nodes = clusterItems();
  const cards = node("div", "card-grid");
  cards.append(metric("节点总量", nodes.length, liveMode ? "当前授权项目的 Node 对象" : "模拟的 Node 对象"));
  cards.append(metric("Ready 节点", nodes.filter((item) => effectiveStatus(item) === "AVAILABLE").length,
    "仅表示节点 Ready 观察"));
  cards.append(metric("需关注 / 不可用", nodes.filter((item) => !["AVAILABLE"].includes(effectiveStatus(item))).length,
    "包含 DEGRADED、UNKNOWN 与 STALE"));
  root.append(cards);
  const page = recordPage(nodes);
  root.append(panel("集群节点", "只读 · 筛选仅影响明细", ["节点", "集群", "身份与来源", "状态", "诊断", "观察窗口"], nodeRows(page.items), page.emptyText));
  root.append(note("源数据缺失、过期或状态不明确时，界面会展示 UNKNOWN/STALE；不将未知状态默认渲染为正常。"));
}

function renderGPUs(root) {
  const items = gpuItems();
  const groups = groupReported(items);
  const now = Date.now();
  const cards = node("div", "card-grid");
  cards.append(metric("GPU 扩展资源类型", groups.has(null) ? "数据不完整" : groups.size, "按扩展资源名称去重"));
  cards.append(metric("Node 上报 Capacity", aggregateReported(groups, "capacity", now), "节点声明总量 · 非可用卡数"));
  cards.append(metric("Node 上报 Allocatable", aggregateReported(groups, "allocatable", now), "非空闲数 · 不扣除运行中 Pod"));
  root.append(cards);
  renderReportedGroups(root, groups, now);
  const page = recordPage(items);
  const rows = page.items.map((item) => [
    node("strong", "name", reportedResourceName(item) ?? "资源名缺失或无效"),
    node("span", "mono", item.resource?.name?.split("/")[0] ?? "—"),
    identityEvidence(item),
    node("span", "mono", reportedQuantity(item, "capacity") ?? "—"),
    node("span", "mono", reportedQuantity(item, "allocatable") ?? "—"),
    pill(item),
    diagnosticCell(item),
    observationWindow(item),
  ]);
  root.append(panel("GPU 资源记录", "原始上报含过期记录 · 不是设备清单或使用率", ["资源名", "节点", "身份与来源", "容量", "Allocatable", "状态", "诊断", "观察窗口"], rows, page.emptyText));
  root.append(note("该视图不包含 PCIe 拓扑、HBM、GPU 使用率、物理设备 UID 或 GPU RELEASED。引入真实 DRA/HAMi 证据前，不得用于成本 FINAL。"));
}

function render() {
  const page = pages[state.page];
  $("page-crumb").textContent = page[0];
  $("page-title").textContent = page[1];
  $("page-desc").textContent = page[2];
  document.querySelectorAll("[data-page]").forEach((button) => {
    const isActive = button.dataset.page === state.page;
    button.classList.toggle("active", isActive);
    if (isActive) button.setAttribute("aria-current", "page");
    else button.removeAttribute("aria-current");
  });
  syncRecordControls();
  const root = $("view");
  clear(root);
  if (!state.loaded || state.failed) {
    root.append(node("div", "empty-state", state.failed ?
      (liveMode ? "Live 数据未验证，请登录或刷新。没有模拟数据回退。" : "无法读取本地 Demo 数据。请检查本地演示服务后重试。") : "正在加载观察数据…"));
    return;
  }
  if (state.page === "dashboard") renderDashboard(root);
  else if (state.page === "clusters") renderClusters(root);
  else renderGPUs(root);
}

// Repaint age-sensitive controls at the next observation boundary. This is
// only a DOM update: a local clock never substitutes for a successful fetch.
function renderTimed() {
  if (freshnessTimer !== null) clearTimeout(freshnessTimer);
  freshnessTimer = null;
  const startedAt = Date.now();
  render();
  if (!state.loaded || state.failed) return;
  let next = Infinity;
  for (const item of state.items) {
    const observed = Date.parse(item.observed_at);
    const expires = Date.parse(item.expires_at);
    if (!Number.isFinite(observed) || !Number.isFinite(expires)) continue;
    if (observed > startedAt && observed < expires) next = Math.min(next, observed);
    if (expires > startedAt) next = Math.min(next, expires);
  }
  if (next < Infinity) {
    const delay = Math.min(15000, Math.max(0, next - Date.now()));
    freshnessTimer = setTimeout(renderTimed, delay);
  }
}

// Shared transport contract; the Demo entry point below always selects demo.
// A future authenticated Live entry point must opt in explicitly. Never fall
// back to demo when a live request or its session fence fails.
async function readObservationSnapshot(mode, fetcher = fetch) {
  if (mode !== "demo" && mode !== "live") throw new Error("unknown observation mode");
  const read = async (path) => {
    const response = await fetcher(path, {
      cache: "no-store", credentials: "same-origin", redirect: "error",
      headers: { Accept: "application/json" },
    });
    if (!response.ok) throw new Error("observation read failed");
    return response.json();
  };
  const sessionFence = async () => {
    const session = await read("/api/v1/console/session");
    if (session?.authenticated !== true || typeof session.project_id !== "string" ||
        !session.project_id || session.project_id.trim() !== session.project_id ||
        typeof session.csrf_token !== "string" || !session.csrf_token ||
        session.csrf_token.trim() !== session.csrf_token) {
      throw new Error("unverified console session");
    }
    // The existing CSRF value is unique per session. Keep it in this call only;
    // it is not returned in the observation payload or persisted in the UI.
    return { project: session.project_id, token: session.csrf_token };
  };
  const before = mode === "live" ? await sessionFence() : null;
  const payload = await read("/api/v1/observations");
  if (payload?.data_mode !== mode || !Array.isArray(payload.items) ||
      !payload.items.every((item) => item && (mode === "demo"
        ? item.source === "synthetic/demo"
        : item.source === "kubernetes/core/v1/node.status" && item.project_id === before.project))) {
    throw new Error("unsafe source, mode or scope");
  }
  if (mode === "live") {
    const after = await sessionFence();
    if (after.project !== before.project || after.token !== before.token) {
      throw new Error("console session or scope changed");
    }
  }
  return payload;
}

// Browser session operations use only existing same-origin endpoints.
// Never persist credentials, cookies, CSRF values or observation snapshots.
async function consoleRequest(path, options = {}, fetcher = fetch) {
  const response = await fetcher(path, {
    ...options, cache: "no-store", credentials: "same-origin", redirect: "error",
    headers: { Accept: "application/json", ...options.headers },
  });
  if (!response.ok) throw new Error("console request failed");
  return response;
}

async function liveLogin(username, password, fetcher = fetch) {
  const response = await consoleRequest("/api/v1/console/login", {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ username, password }),
  }, fetcher);
  if ((await response.json())?.authenticated !== true) throw new Error("login unverified");
}

async function liveLogout(fetcher = fetch) {
  const session = await (await consoleRequest("/api/v1/console/session", {}, fetcher)).json();
  if (session?.authenticated !== true || typeof session.csrf_token !== "string" || !session.csrf_token) {
    throw new Error("logout session unverified");
  }
  const response = await consoleRequest("/api/v1/console/logout", {
    method: "POST", headers: { "X-CCP-CSRF": session.csrf_token },
  }, fetcher);
  if (response.status !== 204) throw new Error("logout unverified");
}

let liveBusy = false;
let livePaused = false;
let liveEpoch = 0;
let liveRefreshPending = false;

function clearLive(message, failed = true) {
  if (failed) resetRecordFilters();
  state.items = [];
  state.generatedAt = "";
  state.loaded = failed;
  state.failed = failed;
  $("connection").textContent = message;
  $("connection").classList.toggle("error", failed);
  $("source").textContent = "未验证";
  $("observed").textContent = "—";
  renderTimed();
}

function liveControls() {
  for (const id of ["login", "logout", "refresh", "username", "password"]) {
    $(id).disabled = liveBusy;
  }
}

async function runLiveAction(action) {
  if (liveBusy) return;
  liveBusy = true;
  const epoch = ++liveEpoch;
  if (action !== "refresh") resetRecordFilters();
  // A loading state must not render even empty success metrics.
  clearLive("正在验证 Live 会话…", false);
  liveControls();
  try {
    if (action === "login") {
      const username = $("username").value;
      const password = $("password").value;
      $("password").value = "";
      await liveLogin(username, password);
    }
    if (action === "logout") {
      livePaused = true;
      await liveLogout();
      if (epoch === liveEpoch) clearLive("已退出登录");
      return;
    }
    const payload = await readObservationSnapshot("live");
    if (epoch !== liveEpoch || document.visibilityState === "hidden") return;
    state.items = payload.items;
    state.generatedAt = payload.generated_at;
    state.loaded = true;
    state.failed = false;
    $("connection").textContent = "Live 数据已验证";
    $("connection").classList.remove("error");
    $("source").textContent = "Kubernetes Node.status";
    $("observed").textContent = timeLabel(payload.generated_at);
    renderTimed();
  } catch {
    if (epoch === liveEpoch) clearLive(action === "logout"
      ? "退出未确认，数据已清除。请重试退出。"
      : "Live 会话或数据读取失败，请登录或刷新。");
  } finally {
    liveBusy = false;
    liveControls();
    if (liveRefreshPending) {
      liveRefreshPending = false;
      if (!livePaused && document.visibilityState !== "hidden") {
        await runLiveAction("refresh");
      }
    }
  }
}

// A visible-page transition must not be lost while an invalidated read is
// finishing. Coalesce such transitions, without queuing periodic polls.
function resumeLive() {
  if (livePaused || document.visibilityState === "hidden") return;
  if (liveBusy) {
    liveRefreshPending = true;
    return;
  }
  return runLiveAction("refresh");
}

function invalidateLive() {
  liveRefreshPending = false;
  liveEpoch++;
  $("password").value = "";
  clearLive("Live 数据已清除，返回页面后重新验证");
}

async function refresh() {
  if (liveMode) {
    livePaused = false;
    return runLiveAction("refresh");
  }
  const button = $("refresh");
  button.disabled = true;
  $("connection").textContent = "读取中…";
  $("connection").classList.remove("error");
  try {
    const payload = await readObservationSnapshot("demo");
    state.items = payload.items;
    state.generatedAt = payload.generated_at;
    state.loaded = true;
    state.failed = false;
    $("connection").textContent = "本地模拟数据已就绪";
    $("source").textContent = "synthetic/demo";
    $("observed").textContent = timeLabel(payload.generated_at);
  } catch {
    // Do not retain a green view after an error or silently reuse stale data.
    resetRecordFilters();
    state.items = [];
    state.loaded = true;
    state.failed = true;
    $("connection").textContent = "Demo 数据无法读取";
    $("connection").classList.add("error");
    $("source").textContent = "未验证";
    $("observed").textContent = "—";
  } finally {
    button.disabled = false;
    renderTimed();
  }
}

document.querySelectorAll("[data-page]").forEach((button) => {
  button.addEventListener("click", () => {
    const target = button.dataset.page;
    if (!Object.hasOwn(pages, target)) return;
    state.page = target;
    renderTimed();
  });
});
$("record-query").addEventListener("input", () => changeRecordFilter(filter => {
  filter.query = $("record-query").value.slice(0, 256);
  filter.page = 0;
}));
$("record-status").addEventListener("change", () => changeRecordFilter(filter => {
  const status = $("record-status").value;
  filter.status = statusValues.has(status) || status === "ATTENTION" ? status : "ALL";
  filter.page = 0;
}));
$("record-reset").addEventListener("click", () => changeRecordFilter(filter => {
  Object.assign(filter, newRecordFilter());
}));
$("record-prev").addEventListener("click", () => changeRecordFilter(filter => { filter.page--; }));
$("record-next").addEventListener("click", () => changeRecordFilter(filter => { filter.page++; }));
$("refresh").addEventListener("click", refresh);
document.addEventListener("visibilitychange", () => {
  if (!liveMode) {
    if (document.visibilityState === "visible") renderTimed();
    return;
  }
  if (document.visibilityState === "hidden") invalidateLive();
  else void resumeLive();
});
if (liveMode) {
  $("login").addEventListener("click", () => {
    if (liveBusy) return;
    livePaused = false;
    return runLiveAction("login");
  });
  $("logout").addEventListener("click", () => runLiveAction("logout"));
  window.addEventListener("pagehide", invalidateLive);
  window.addEventListener("pageshow", (event) => {
    if (event.persisted) void resumeLive();
  });
  setInterval(() => {
    if (!livePaused && document.visibilityState !== "hidden") void runLiveAction("refresh");
  }, 15000);
}
refresh();
