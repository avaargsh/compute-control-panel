"use strict";

// Standalone, dependency-free product-preview UI. The production React
// console will reuse the same observation wire contract, not this demo server.
const $ = (id) => document.getElementById(id);
const liveMode = document.body?.dataset?.mode === "live";
const state = { page: "dashboard", items: [], generatedAt: "", loaded: false, failed: false };
let freshnessTimer = null;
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

function effectiveStatus(item) {
  if (!item || !statusValues.has(item.status)) return "UNKNOWN";
  if (!item.observed_at || !item.expires_at ||
      Number.isNaN(Date.parse(item.observed_at)) ||
      Number.isNaN(Date.parse(item.expires_at))) return "UNKNOWN";
  if (Date.now() >= Date.parse(item.expires_at)) return "STALE";
  if (Date.now() < Date.parse(item.observed_at)) return "UNKNOWN";
  return item.status;
}

function pill(item) {
  const status = effectiveStatus(item);
  return node("span", "pill " + status, statusNames[status]);
}

function metric(title, value, hint) {
  const card = node("article", "metric-card");
  card.append(node("div", "metric-label", title));
  card.append(node("div", "metric-value", value));
  card.append(node("div", "metric-hint", hint));
  return card;
}

function panel(title, subtitle, labels, rows, compact = false) {
  const box = node("section", compact ? "panel panel-compact" : "panel");
  const header = node("div", "panel-head");
  header.append(node("h2", "", title));
  header.append(node("span", "", subtitle));
  box.append(header);
  const wrap = node("div", "table-wrap");
  const table = node("table");
  const thead = node("thead");
  const tr = node("tr");
  if (compact) {
    for (const [element, role] of [[table, "table"], [thead, "rowgroup"], [tr, "row"]]) {
      element.setAttribute("role", role);
    }
    table.setAttribute("aria-label", title);
  }
  for (const label of labels) {
    const th = node("th", "", label);
    th.setAttribute("scope", "col");
    if (compact) th.setAttribute("role", "columnheader");
    tr.append(th);
  }
  thead.append(tr);
  table.append(thead);
  const tbody = node("tbody");
  if (compact) tbody.setAttribute("role", "rowgroup");
  for (const row of rows) {
    const line = node("tr");
    if (compact) line.setAttribute("role", "row");
    for (const [index, cell] of row.entries()) {
      const td = node("td");
      if (compact) {
        td.setAttribute("role", "cell");
        const label = node("span", "compact-label", labels[index]);
        label.setAttribute("aria-hidden", "true");
        td.append(label);
      }
      if (typeof cell === "string" || typeof cell === "number") {
        if (compact) td.append(node("span", "", String(cell)));
        else td.textContent = String(cell);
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
  if (rows.length === 0) box.append(node("div", "empty-state", "没有可显示的观察记录"));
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

function sumReported(items, key) {
  if (items.length === 0) return "未上报";
  let sum = 0n;
  for (const item of items) {
    const value = reportedQuantity(item, key);
    if (value === null) return "数据不完整";
    sum += BigInt(value);
  }
  return sum.toString();
}

function nodeRows(items) {
  return items.map((item) => [
    node("strong", "name", item.resource?.name ?? "未知节点"),
    node("span", "mono", item.resource?.cluster_id ?? "—"),
    pill(item),
    node("span", "mono", item.reason_code || "—"),
    timeLabel(item.observed_at),
  ]);
}

function renderDashboard(root) {
  const nodes = clusterItems();
  const gpus = gpuItems();
  const cards = node("div", "card-grid");
  cards.append(metric(liveMode ? "已观察集群" : "纳管集群（演示）", new Set(nodes.map((item) => item.resource?.cluster_id)).size,
    liveMode ? "仅当前授权项目的观察结果" : "集群连接未实际建立"));
  cards.append(metric("节点上报数量", nodes.length, "包含正常与异常节点"));
  cards.append(metric("GPU 资源上报容量", sumReported(gpus, "capacity"),
    "来自 Node.status.capacity · 不代表空闲 GPU"));
  root.append(cards);
  root.append(panel("节点状态", liveMode ? "观察来源：Kubernetes Node.status" : "观察来源：synthetic/demo", ["节点", "集群", "状态", "诊断代码", "观察时间"], nodeRows(nodes)));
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
  root.append(panel("集群节点", "只读 · 不支持创建或修改", ["节点", "集群", "状态", "诊断原因", "观察时间"], nodeRows(nodes)));
  root.append(note("源数据缺失、过期或状态不明确时，界面会展示 UNKNOWN/STALE；不将未知状态默认渲染为正常。"));
}

const gpuDiagnosisHints = new Map([
  ["NODE_ALLOCATABLE_NOT_FREE_CAPACITY", ["节点上报值不能证明 GPU 空闲", "核对设备观测和工作负载分配后，再判断设备是否可用。"]],
  ["OBSERVATION_EXPIRED", ["观察已过期", "刷新数据；若仍过期，检查观测源是否持续上报。"]],
  ["OBSERVATION_IN_FUTURE", ["观察时间晚于当前时间", "核对浏览器和观测源的时钟；时间一致后再刷新。"]],
  ["OBSERVATION_INVALID", ["观察证据不完整", "检查来源、观察时间和有效期，确认后再刷新。"]],
]);

function gpuDiagnosis(item) {
  const sourceCode = typeof item.reason_code === "string" ? item.reason_code : "";
  const observed = Date.parse(item.observed_at);
  const expires = Date.parse(item.expires_at);
  let code = sourceCode;
  if (sourceCode === "OBSERVATION_INVALID" || !Number.isFinite(observed) ||
      !Number.isFinite(expires) || expires <= observed) {
    code = "OBSERVATION_INVALID";
  } else if (effectiveStatus(item) === "STALE") {
    code = "OBSERVATION_EXPIRED";
  } else if (Date.now() < observed) {
    code = "OBSERVATION_IN_FUTURE";
  }
  const [label, next] = gpuDiagnosisHints.get(code) ??
    ["原因尚未解释", "核对观测来源和原始证据码，不要据此判断设备可用。"];
  const diagnosis = node("div", "gpu-diagnosis");
  diagnosis.append(node("strong", "name", label));
  diagnosis.append(node("span", "diagnosis-next", next));
  diagnosis.append(node("code", "diagnosis-code mono", sourceCode || "未提供原始证据码"));
  return diagnosis;
}

function renderGPUs(root) {
  const items = gpuItems();
  const cards = node("div", "card-grid");
  cards.append(metric("GPU 扩展资源类型", items.length, "按节点与资源名称统计"));
  cards.append(metric("Node 上报 Capacity", sumReported(items, "capacity"), "节点声明总量 · 非可用卡数"));
  cards.append(metric("Node 上报 Allocatable", sumReported(items, "allocatable"), "不代表空闲 GPU · 未扣除运行中 Pod 的占用"));
  root.append(cards);
  const rows = items.map((item) => [
    node("strong", "name", item.reported_quantity?.resource_name ?? "未知资源类型"),
    node("span", "mono", item.resource?.name?.split("/")[0] ?? "—"),
    node("span", "mono", reportedQuantity(item, "capacity") ?? "—"),
    node("span", "mono", reportedQuantity(item, "allocatable") ?? "—"),
    pill(item),
    gpuDiagnosis(item),
    timeLabel(item.observed_at),
  ]);
  root.append(panel("GPU 资源记录", "不是设备清单，也不是实际使用率", ["资源名", "节点", "容量", "Allocatable", "状态", "证据原因", "观察时间"], rows, true));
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
  state.items = [];
  state.generatedAt = "";
  state.loaded = true;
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
  clearLive("正在验证 Live 会话…", false);
  // A loading state must not render even empty success metrics.
  state.loaded = false;
  renderTimed();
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
