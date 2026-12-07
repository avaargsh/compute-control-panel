"use strict";

// Standalone, dependency-free product-preview UI. The production React
// console will reuse the same observation wire contract, not this demo server.
const $ = (id) => document.getElementById(id);
const liveMode = document.body?.dataset?.mode === "live";
const state = { page: "dashboard", selectedNode: null, selectedGPUReport: null, selectedGPUKey: null, gpuReturnNode: null, items: [], generatedAt: "", loaded: false, failed: false };
let liveRecovery = null;
let liveGPUReferences = null;
// Static administrator help only; retain expansion within the verified session.
let offlineGuideOpen = false;
let freshnessTimer = null;
// Track the last rendered in-memory snapshot so row indices can never restore
// focus onto another observation after a fetch.
let renderedItems = null;
let renderedPage = null;
const recordPageSize = 50;
// Only local presentation choices. Never send filters to the API or persist
// them in a URL, browser storage, or across a failed/hidden Live session.
const recordFilters = { clusters: newRecordFilter(), gpus: newRecordFilter() };

function newRecordFilter() {
  return { query: "", status: "ALL", resourceName: "", comparison: "ALL", nodeGPU: "ALL", page: 0 };
}

function activeRecordFilter() {
  return Object.hasOwn(recordFilters, state.page) ? recordFilters[state.page] : null;
}

function resetRecordFilters() {
  offlineGuideOpen = false;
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
// Freshness is an observation-time property, not a device health verdict.
const gpuFreshnessNames = { CURRENT: "观察有效", UNKNOWN: "时间未验证", STALE: "观察过期" };
const nodeStatusOptions = [["ALL", "全部状态"], ["ATTENTION", "全部需关注"], ...Object.entries(statusNames)];
const gpuStatusOptions = [["ALL", "全部观察"], ...Object.entries(gpuFreshnessNames)];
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

function effectiveStatus(item, now) {
  const freshness = observationFreshness(item, now);
  if (freshness !== "CURRENT") return freshness;
  // A Node-reported resource counter never proves physical availability.
  if (item.resource?.kind === "NodeGPUResource") return "UNKNOWN";
  return item.status;
}

function pill(item, now) {
  const status = effectiveStatus(item, now);
  return node("span", "pill " + status, statusNames[status]);
}

function gpuFreshnessPill(item, now) {
  const freshness = observationFreshness(item, now);
  return node("span", "pill " + freshness, gpuFreshnessNames[freshness]);
}

function gpuStatusCell(item, now) {
  const box = node("div", "gpu-observation-state");
  box.append(gpuFreshnessPill(item, now));
  box.append(evidenceField("物理设备状态", "未验证"));
  return box;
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

function diagnosticText(item, now) {
  const freshness = observationFreshness(item, now);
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

function diagnosticCell(item, now) {
  const box = node("div", "diagnostic-stack");
  box.append(node("div", "diagnostic-text", diagnosticText(item, now)));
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

function panel(title, subtitle, labels, rows, emptyContent = "没有可显示的观察记录", compact = false) {
  const box = node("section", compact ? "panel panel-compact" : "panel");
  const header = node("div", "panel-head");
  header.append(node("h2", "", title));
  header.append(node("span", "", subtitle));
  box.append(header);
  const wrap = node("div", "table-wrap");
  wrap.id = "record-table-" + title.replace(/\s+/g, "-");
  wrap.tabIndex = rows.length ? 0 : -1;
  wrap.setAttribute("role", "region");
  wrap.setAttribute("aria-label", title + (compact ? "（宽屏表格可横向滚动）" : "（表格可横向滚动）"));
  if (rows.length && !compact) box.append(node("p", "table-scroll-hint", "左右滑动查看完整表格"));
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
  if (rows.length === 0) box.append(emptyContent instanceof Node ? emptyContent : node("div", "empty-state", emptyContent));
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

// A contradiction is meaningful only when both raw counters are valid.
function reportedCounters(item) {
  const capacity = reportedQuantity(item, "capacity");
  const allocatable = reportedQuantity(item, "allocatable");
  const difference = capacity === null || allocatable === null ? null : BigInt(capacity) - BigInt(allocatable);
  return { capacity, allocatable, difference };
}

function reportedQuantityEvidence(label, item, key) {
  const raw = reportedQuantity(item, key);
  const field = evidenceField(label, raw ?? "未上报或无效");
  // Preserve the source value verbatim. A reported zero is not a missing
  // observation, nor does it establish the state of any physical GPU.
  if (raw !== null && /^0+$/.test(raw)) {
    field.classList.add("reported-zero");
    field.append(node("span", "reported-zero-note", "明确上报零值"));
  }
  return field;
}

function reportedResourceName(item) {
  const name = item.reported_quantity?.resource_name;
  return typeof name === "string" && /^[A-Za-z0-9.-]+\/[A-Za-z0-9._-]+$/.test(name) ? name : null;
}

// Compare only the two counters in one current extended-resource report.
// This is a declaration difference, not device identity, utilization or free
// capacity. Do not combine differences across heterogeneous resource names.
const comparisonKinds = new Set(["ALL", "LOWER", "EQUAL", "UNVERIFIED"]);

function compareReported(item, now) {
  if (item.resource?.kind !== "NodeGPUResource" || !reportedResourceName(item)) {
    return { kind: "UNVERIFIED", reason: "资源名缺失或无效" };
  }
  const freshness = observationFreshness(item, now);
  if (freshness !== "CURRENT") return { kind: "UNVERIFIED", reason: freshness === "STALE" ? "观察已过期" : "观察时间未验证" };
  const { difference } = reportedCounters(item);
  if (difference === null) return { kind: "UNVERIFIED", reason: "上报数量缺失或无效" };
  if (difference < 0n) return { kind: "UNVERIFIED", reason: "Allocatable 大于 Capacity" };
  return difference === 0n ? { kind: "EQUAL" } : { kind: "LOWER", difference };
}

function comparisonText(item, now) {
  const comparison = compareReported(item, now);
  if (comparison.kind === "LOWER") return "Allocatable 比 Capacity 少 " + comparison.difference + "（上报单位）";
  if (comparison.kind === "EQUAL") return "上报数量相等";
  return "不可比较（" + comparison.reason + "）";
}

function renderGPUComparison(root, items, now) {
  if (!items.length) return;
  const snapshot = state.items;
  const counts = { LOWER: 0, EQUAL: 0, UNVERIFIED: 0 };
  for (const item of items) counts[compareReported(item, now).kind]++;
  const summary = node("div", "attention-summary gpu-comparison-summary");
  summary.setAttribute("role", "region");
  summary.setAttribute("aria-labelledby", "gpu-comparison-title");
  const message = node("div", "dashboard-task-message");
  const title = node("h2", "", "GPU 上报数量核对");
  title.id = "gpu-comparison-title";
  message.append(title);
  const breakdown = node("p", "dashboard-task-breakdown",
    `差异 ${counts.LOWER} · 相等 ${counts.EQUAL} · 不可比较 ${counts.UNVERIFIED}`);
  breakdown.id = "gpu-comparison-counts";
  message.append(breakdown);
  message.append(node("p", "", "按当前快照的上报记录计数；差异指 Allocatable 小于 Capacity。"));
  message.append(node("p", "", "不是 GPU 占用、空闲或故障数量。"));
  summary.append(message);
  const actions = node("div", "dashboard-task-actions");
  for (const [kind, label] of [["LOWER", "查看差异记录"], ["UNVERIFIED", "查看不可比较记录"]]) {
    if (!counts[kind]) continue;
    const action = node("button", "refresh-btn", label);
    action.type = "button";
    action.id = "gpu-comparison-" + kind;
    action.addEventListener("click", () => {
      const clickedAt = Date.now();
      if (!state.loaded || state.failed || state.page !== "gpus" || state.items !== snapshot ||
          action.isConnected === false || document.visibilityState === "hidden" ||
          !gpuItems().some(item => compareReported(item, clickedAt).kind === kind)) return;
      resetDetails();
      recordFilters.gpus = { ...newRecordFilter(), comparison: kind };
      renderTimed();
      $("record-comparison").focus();
    });
    actions.append(action);
  }
  if (actions.children.length) summary.append(actions);
  root.append(summary);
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
  const counters = items.map(reportedCounters);
  // A contradictory current report invalidates both totals for this
  // resource name; never hide the conflict by summing independent fields.
  if (counters.some(({ difference }) => difference !== null && difference < 0n)) return "数据冲突";
  let sum = 0n;
  for (const counter of counters) {
    const value = counter[key];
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

function resourceGroupAction(name) {
  const snapshot = state.items;
  const action = node("button", "filter-button resource-group-action", "查看明细");
  action.type = "button";
  action.id = "gpu-group-" + (name === null ? invalidResourceOption : encodeURIComponent(name));
  action.setAttribute("aria-label", "查看 " + (name ?? "资源名缺失或无效") + " 的上报明细");
  action.addEventListener("click", () => {
    // A detached action from a replaced or denied snapshot must not restore
    // a resource type that is no longer part of the current evidence.
    if (!state.loaded || state.failed || state.items !== snapshot) return;
    resetDetails();
    state.page = "gpus";
    recordFilters.gpus = { ...newRecordFilter(), resourceName: name };
    renderTimed();
    $("record-resource").focus();
  });
  return action;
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
    resourceGroupAction(name),
  ]);
}

function renderReportedGroups(root, groups, now) {
  if (groups.size > 0) {
    root.append(panel("按资源名汇总", "不同资源单位不相加 · 查看对应明细 · 过期、无效或冲突记录不计为当前总量",
      ["扩展资源名", "上报记录数", "Capacity", "Allocatable", "操作"], reportedGroupRows(groups, now), undefined, true));
  }
}

// Values beginning with "!" cannot be valid extended resource names.
// null in the filter represents an invalid/missing reported resource name.
const invalidResourceOption = "!invalid";
const absentResourceOption = "!absent";

function syncResourceFilter(filter) {
  const field = $("record-resource-field");
  const select = $("record-resource");
  const visible = state.page === "gpus" && !state.failed;
  const ready = visible && state.loaded;
  field.hidden = !visible;
  select.disabled = !ready;
  const choices = [["", "全部资源类型"]];
  let selected = "";
  if (ready) {
    const groups = groupReported(gpuItems());
    for (const name of [...groups.keys()].filter(name => name !== null).sort()) choices.push([name, name]);
    if (groups.has(null)) choices.push([invalidResourceOption, "资源名缺失或无效"]);
    if (filter.resourceName !== "") {
      if (groups.has(filter.resourceName)) selected = filter.resourceName ?? invalidResourceOption;
      else {
        // Keep the filter narrow, but don't put an old snapshot name into
        // the current controls when it no longer has authorized evidence.
        choices.push([absentResourceOption, "已选类型本次未上报"]);
        selected = absentResourceOption;
      }
    }
  }
  // Avoid replacing unchanged options during typing or freshness repaint.
  if (select.children.length !== choices.length ||
      choices.some(([value, label], i) => select.children[i].value !== value || select.children[i].textContent !== label)) {
    clear(select);
    for (const [value, label] of choices) {
      const option = node("option", "", label);
      option.value = value;
      select.append(option);
    }
  }
  if (select.value !== selected) select.value = selected;
}

function syncRecordControls() {
  const filter = activeRecordFilter();
  $("record-filter").hidden = !filter || state.failed;
  // Avoid rewriting the unchanged input value: the toolbar is outside the
  // re-rendered data section, so typing and focus survive ordinary refresh.
  const query = filter?.query ?? "";
  const status = filter?.status ?? "ALL";
  if ($("record-query").value !== query) $("record-query").value = query;
  const gpuPage = state.page === "gpus";
  const select = $("record-status");
  const choices = gpuPage ? gpuStatusOptions : nodeStatusOptions;
  $("record-status-label").textContent = gpuPage ? "观察新鲜度" : "状态筛选";
  if (select.children.length !== choices.length ||
      choices.some(([value, label], i) => select.children[i].value !== value || select.children[i].textContent !== label)) {
    clear(select);
    for (const [value, label] of choices) {
      const option = node("option", "", label);
      option.value = value;
      select.append(option);
    }
  }
  if (select.value !== status) select.value = status;
  const nodeGPUVisible = state.page === "clusters" && !state.failed;
  $("record-node-gpu-field").hidden = !nodeGPUVisible;
  $("record-node-gpu").disabled = !nodeGPUVisible || !state.loaded;
  const nodeGPU = nodeGPUVisible && state.loaded ? filter.nodeGPU : "ALL";
  if ($("record-node-gpu").value !== nodeGPU) $("record-node-gpu").value = nodeGPU;
  syncResourceFilter(filter);
  const comparisonVisible = state.page === "gpus" && !state.failed;
  $("record-comparison-field").hidden = !comparisonVisible;
  $("record-comparison").disabled = !comparisonVisible || !state.loaded;
  const comparison = comparisonVisible && state.loaded ? filter.comparison : "ALL";
  if ($("record-comparison").value !== comparison) $("record-comparison").value = comparison;
  $("record-prev").disabled = true;
  $("record-next").disabled = true;
  $("record-count").textContent = state.loaded && !state.failed ? "" : "正在读取…";
  if (state.failed || !filter) $("record-count").textContent = "";
}

function recordMatches(item, filter, now) {
  if (filter.resourceName !== "" &&
      (item.resource?.kind !== "NodeGPUResource" || reportedResourceName(item) !== filter.resourceName)) return false;
  if (filter.comparison !== "ALL" && compareReported(item, now).kind !== filter.comparison) return false;
  if (item.resource?.kind === "NodeGPUResource") {
    if (filter.status !== "ALL" && observationFreshness(item, now) !== filter.status) return false;
  } else {
    const status = effectiveStatus(item, now);
    if (filter.status === "ATTENTION" && status === "AVAILABLE") return false;
    if (filter.status !== "ALL" && filter.status !== "ATTENTION" && status !== filter.status) return false;
  }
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

function matchingRecords(items, filter, now) {
  const owners = filter.nodeGPU === "CURRENT" ? currentGPUReportOwners(now) : null;
  return items.filter(item => (!owners || owners.has(item)) && recordMatches(item, filter, now));
}

function recordPage(items, now) {
  const filter = activeRecordFilter();
  const matched = matchingRecords(items, filter, now);
  const lastPage = Math.max(0, Math.ceil(matched.length / recordPageSize) - 1);
  filter.page = Math.max(0, Math.min(lastPage, filter.page));
  const start = filter.page * recordPageSize;
  const end = Math.min(start + recordPageSize, matched.length);
  const count = "匹配 " + matched.length + " / " + items.length +
    (matched.length ? " · 显示 " + (start + 1) + "–" + end : "");
  $("record-count").textContent = count;
  const hasPrevious = filter.page > 0;
  const hasNext = filter.page < lastPage;
  $("record-prev").disabled = !hasPrevious;
  $("record-next").disabled = !hasNext;
  return {
    items: matched.slice(start, end),
    count, hasPrevious, hasNext, hasRecords: items.length > 0,
  };
}

// Empty results are distinct from a failed read or from a physical absence.
// Actions operate only on the verified snapshot that rendered the panel.
function recordEmptyState(hasRecords, kind, title) {
  const snapshot = state.items;
  const viewPage = state.page;
  const empty = node("div", "empty-state record-empty");
  const label = hasRecords ? "没有符合筛选条件的记录" :
    kind === "gpu" ? "本次快照没有 GPU 资源上报" : "本次快照没有节点上报";
  const hint = hasRecords ? "当前快照有其他记录；清除筛选即可查看全部明细。" :
    kind === "gpu" ? "未上报不代表物理 GPU 为零。核对节点资源上报与资源名称配置后重新读取。" :
      "当前读取成功，但没有节点观察。核对授权项目及数据源配置后重新读取。";
  empty.append(node("p", "record-empty-title", label));
  empty.append(node("p", "record-empty-hint", hint));
  const action = node("button", "refresh-btn", hasRecords ? "清除筛选" : "重新读取");
  action.type = "button";
  action.id = hasRecords ? "record-empty-reset" : "record-empty-refresh";
  action.addEventListener("click", async () => {
    if (!state.loaded || state.failed || action.disabled || action.isConnected === false ||
        state.page !== viewPage || state.items !== snapshot || document.visibilityState === "hidden") return;
    if (hasRecords) {
      changeRecordFilter(filter => Object.assign(filter, newRecordFilter()));
      const region = $("record-table-" + title.replace(/\s+/g, "-"));
      region?.focus({ preventScroll: true });
      region?.scrollIntoView?.({ block: "start" });
      return;
    }
    if ($("refresh").disabled) return;
    action.disabled = true;
    await refresh();
    if (state.page === viewPage && document.visibilityState !== "hidden" && document.activeElement === document.body) {
      ($("record-empty-refresh") ?? $("live-recovery-action") ?? $("refresh"))?.focus();
    }
  });
  empty.append(action);
  return empty;
}

// Keep the same filter and page as the toolbar; the bottom controls are
// useful when the operator has scrolled through a full page of records.
function appendRecordPageFooter(table, page, title) {
  if (!page.hasPrevious && !page.hasNext) return;
  const snapshot = state.items;
  const viewPage = state.page;
  const footer = node("nav", "record-page-footer");
  footer.setAttribute("aria-label", "底部明细分页");
  footer.append(node("span", "record-bottom-count", page.count));
  const controls = node("div", "record-pagination");
  for (const [id, label, direction, enabled] of [
    ["record-bottom-prev", "上一页", -1, page.hasPrevious],
    ["record-bottom-next", "下一页", 1, page.hasNext],
  ]) {
    const action = node("button", "refresh-btn", label);
    action.id = id;
    action.type = "button";
    action.disabled = !enabled;
    action.setAttribute("aria-label", label + "（明细底部）");
    action.addEventListener("click", () => {
      if (action.disabled || action.isConnected === false || state.failed || !state.loaded ||
          state.page !== viewPage || state.items !== snapshot) return;
      changeRecordFilter(filter => { filter.page += direction; });
      // Start the next page at its first record, not at the top of the
      // toolbar or within a now-replaced row. The region is keyboard accessible.
      const region = $("record-table-" + title.replace(/\s+/g, "-"));
      region?.focus({ preventScroll: true });
      region?.scrollIntoView?.({ block: "start" });
    });
    controls.append(action);
  }
  footer.append(controls);
  table.append(footer);
}

function changeRecordFilter(update) {
  const filter = activeRecordFilter();
  if (!filter || state.failed) return;
  update(filter);
  renderTimed();
}

// A name alone is not a Node identity: require the scoped cluster and UID.
function nodeIdentity(item) {
  const parts = [item.project_id, item.resource?.cluster_id, item.resource?.name, item.resource?.uid];
  return parts.every(value => typeof value === "string" && value.trim() !== "") ? JSON.stringify(parts) : null;
}

function resetDetails() {
  state.selectedNode = null;
  state.selectedGPUReport = null;
  state.selectedGPUKey = null;
  state.gpuReturnNode = null;
}

function openNode(item) {
  const identity = nodeIdentity(item);
  const nodes = clusterItems();
  if (!identity || !nodes.includes(item) || nodes.filter(owner => nodeIdentity(owner) === identity).length !== 1) return;
  if (state.page !== "clusters") {
    recordFilters.clusters = newRecordFilter();
    recordFilters.clusters.page = Math.floor(nodes.indexOf(item) / recordPageSize);
  }
  resetDetails();
  state.page = "clusters";
  state.selectedNode = identity;
  renderTimed();
  $("node-detail-close")?.focus();
}

function nodeButtonID(item) {
  return "node-record-" + state.items.indexOf(item);
}

function nodeName(item) {
  const name = item.resource?.name ?? "未知节点";
  const identity = nodeIdentity(item);
  if (!identity || clusterItems().filter(owner => nodeIdentity(owner) === identity).length !== 1) {
    const label = node("strong", "name", name);
    label.setAttribute("title", "节点身份缺失或不唯一，无法定位详情");
    return label;
  }
  const button = node("button", "node-detail-link", name);
  button.type = "button";
  button.id = nodeButtonID(item);
  button.setAttribute("aria-label", "查看节点 " + name + "（" + item.resource.cluster_id + "）详情");
  button.addEventListener("click", () => openNode(item));
  return button;
}

// Node and counters in both inventory adapters share an explicit owner,
// resourceVersion and collection interval. Refuse name-only or mixed-version
// joins; an empty result is not evidence of a GPU-free Node.
function matchesGPUReport(owner, item) {
  const resource = owner.resource;
  const scope = [
    owner.project_id, resource.cluster_id, resource.name, resource.uid,
    resource.resource_version, owner.source, owner.source_revision,
  ];
  if (!scope.every(value => typeof value === "string" && value.trim()) ||
      !Number.isFinite(Date.parse(owner.observed_at)) ||
      !(Date.parse(owner.expires_at) > Date.parse(owner.observed_at))) return false;
  const name = reportedResourceName(item);
  return name !== null &&
    item.project_id === owner.project_id &&
    item.resource.cluster_id === resource.cluster_id &&
    item.resource.node_uid === resource.uid &&
    item.resource.name === resource.name + "/" + name &&
    item.resource.resource_version === resource.resource_version &&
    item.source === owner.source && item.source_revision === owner.source_revision &&
    item.observed_at === owner.observed_at && item.expires_at === owner.expires_at;
}

function associatedGPUReports(owner) {
  return gpuItems().filter(item => matchesGPUReport(owner, item));
}

function associatedNode(report, nodes = clusterItems()) {
  const matches = nodes.filter(owner => matchesGPUReport(owner, report));
  if (matches.length !== 1) return null;
  const identity = nodeIdentity(matches[0]);
  // The Node explorer also requires a unique Node object identity.
  return identity && nodes.filter(owner => nodeIdentity(owner) === identity).length === 1 ? matches[0] : null;
}

// Count distinct, uniquely attributed Nodes, not counters or devices.
// Only a current observation window qualifies; zero quantities still count
// as reports. Nothing here asserts hardware presence, health or free capacity.
function currentGPUReportOwners(now) {
  const owners = new Set();
  const nodesByUID = new Map();
  for (const owner of clusterItems()) {
    const uid = owner.resource.uid;
    if (!nodesByUID.has(uid)) nodesByUID.set(uid, []);
    nodesByUID.get(uid).push(owner);
  }
  for (const report of gpuItems()) {
    if (observationFreshness(report, now) !== "CURRENT") continue;
    // UID is only a lookup bucket; associatedNode still verifies every
    // scope, version and window field and refuses ambiguous identities.
    const owner = associatedNode(report, nodesByUID.get(report.resource.node_uid) ?? []);
    if (owner && observationFreshness(owner, now) === "CURRENT") owners.add(owner);
  }
  return owners;
}

// This is the identity of a Node-reported counter, never a device identity.
// A row with incomplete or ambiguous ownership is inspectable in its original
// snapshot but cannot be automatically carried into a new snapshot.
function gpuReportKey(item) {
  if (!item || item.resource?.kind !== "NodeGPUResource") return null;
  const parts = [item.project_id, item.resource.cluster_id, item.resource.node_uid,
    item.resource.name, reportedResourceName(item), item.source];
  return parts.every(value => typeof value === "string" && value.trim()) ? JSON.stringify(parts) : null;
}

function uniqueGPUReport(key, items) {
  if (!key) return null;
  const matching = items.filter(item => gpuReportKey(item) === key);
  return matching.length === 1 ? matching[0] : null;
}

function replaceObservationItems(items) {
  state.gpuReturnNode = null;
  state.items = items;
  state.selectedGPUReport = uniqueGPUReport(state.selectedGPUKey, items);
  if (!state.selectedGPUReport) state.selectedGPUKey = null;

  // New verified snapshots can change record order or insert earlier rows.
  // Follow the selected identity within the current filter, not its old page.
  // Only do this on snapshot replacement, never on explicit page navigation.
  let records, selected;
  if (state.page === "clusters" && state.selectedNode !== null) {
    records = clusterItems();
    const matching = records.filter(item => nodeIdentity(item) === state.selectedNode);
    selected = matching.length === 1 ? matching[0] : null;
  } else if (state.page === "gpus" && state.selectedGPUReport) {
    records = gpuItems();
    selected = state.selectedGPUReport;
  } else {
    return;
  }
  const filter = activeRecordFilter();
  const now = Date.now();
  const index = selected ? matchingRecords(records, filter, now).indexOf(selected) : -1;
  if (index < 0) resetDetails();
  else filter.page = Math.floor(index / recordPageSize);
}

function gpuReportButtonID(item) {
  return "gpu-report-" + state.items.indexOf(item);
}

function openGPUReport(item, fromNode) {
  if (!state.items.includes(item)) return;
  const returnNode = state.page === "clusters" && fromNode &&
    state.selectedNode === nodeIdentity(fromNode) && associatedNode(item) === fromNode ? fromNode : null;
  if (state.page !== "gpus") {
    recordFilters.gpus = newRecordFilter();
    recordFilters.gpus.page = Math.floor(gpuItems().indexOf(item) / recordPageSize);
  }
  resetDetails();
  state.page = "gpus";
  state.selectedGPUReport = item;
  state.gpuReturnNode = returnNode;
  const key = gpuReportKey(item);
  state.selectedGPUKey = uniqueGPUReport(key, state.items) === item ? key : null;
  renderTimed();
  $("gpu-detail-close")?.focus();
}

function gpuReportName(item, fromNode) {
  const name = reportedResourceName(item) ?? "资源名缺失或无效";
  const button = node("button", "node-detail-link", name);
  button.type = "button";
  button.id = gpuReportButtonID(item);
  button.setAttribute("aria-label", "查看 GPU 上报 " + (item.resource.name ?? name) +
    "（" + (item.resource.cluster_id ?? "集群未上报") + "）详情");
  button.addEventListener("click", () => openGPUReport(item, fromNode));
  return button;
}

function gpuReturnIndex(item, now) {
  const origin = state.gpuReturnNode;
  if (!origin || associatedNode(item) !== origin) return -1;
  const filter = recordFilters.clusters;
  return matchingRecords(clusterItems(), filter, now).indexOf(origin);
}

function renderGPUDetail(item, now) {
  const detail = node("section", "panel gpu-detail");
  detail.setAttribute("aria-label", "GPU 资源上报详情");
  const header = node("div", "panel-head");
  header.append(node("h2", "", "GPU 资源上报详情"));
  const close = node("button", "filter-button", gpuReturnIndex(item, now) >= 0 ? "返回节点详情" : "关闭 GPU 详情");
  close.type = "button";
  close.id = "gpu-detail-close";
  close.addEventListener("click", () => {
    if (state.selectedGPUReport !== item) return;
    const trigger = gpuReportButtonID(item);
    const index = gpuReturnIndex(item, Date.now());
    const origin = state.gpuReturnNode;
    resetDetails();
    if (index >= 0) {
      state.page = "clusters";
      state.selectedNode = nodeIdentity(origin);
      recordFilters.clusters.page = Math.floor(index / recordPageSize);
    }
    renderTimed();
    ($(trigger) ?? $("record-query"))?.focus();
  });
  header.append(close);
  detail.append(header);

  if (liveMode) {
    const snapshot = state.items;
    const next = node("div", "gpu-detail-diagnostic");
    next.append(node("p", "", "独立诊断源，不绑定当前 GPU 上报"));
    const action = node("button", "filter-button", "查看独立诊断入口");
    action.type = "button";
    action.id = "gpu-detail-reference-action";
    action.addEventListener("click", () => {
      if (state.page !== "gpus" || !state.loaded || state.failed || state.items !== snapshot ||
          state.selectedGPUReport !== item || action.isConnected === false ||
          document.visibilityState === "hidden") return;
      $("gpu-reference-action")?.focus();
    });
    next.append(action);
    detail.append(next);
  }

  const fields = node("div", "detail-grid");
  const primary = node("div", "evidence-stack");
  primary.append(evidenceField("扩展资源名", reportedResourceName(item) ?? "未上报或无效"));
  primary.append(evidenceField("上报记录名称", item.resource.name));
  primary.append(reportedQuantityEvidence("Capacity（上报）", item, "capacity"));
  primary.append(reportedQuantityEvidence("Allocatable（上报）", item, "allocatable"));
  primary.append(evidenceField("上报数量核对", comparisonText(item, now)));
  primary.append(node("div", "evidence-label", "观察新鲜度（非物理设备状态）"));
  primary.append(gpuFreshnessPill(item, now));
  primary.append(evidenceField("物理设备状态", "未验证"));
  fields.append(primary);
  fields.append(identityEvidence(item));
  fields.append(observationWindow(item));
  const diagnostics = diagnosticCell(item, now);
  diagnostics.append(evidenceField("诊断说明（来源）", item.message));
  diagnostics.append(evidenceField("证据引用（如有）", item.evidence_ref));
  fields.append(diagnostics);
  detail.append(fields);

  const owner = associatedNode(item);
  const relation = node("div", "gpu-detail-relation");
  if (owner) {
    relation.append(node("span", "", "已匹配同一项目、集群、Node UID、版本与观察窗口。"));
    const action = node("button", "filter-button", "查看所属节点");
    action.type = "button";
    action.id = "gpu-owner-link";
    action.addEventListener("click", () => {
      if (state.items.includes(item) && associatedNode(item) === owner) openNode(owner);
    });
    relation.append(action);
  } else {
    relation.append(node("span", "", "没有唯一且同版本的关联节点；不根据名称推断。"));
  }
  detail.append(relation);
  detail.append(note("只展示 Node 上报数量与来源证据，不代表空闲 GPU 或物理设备状态。过期记录仅供追溯，证据引用未独立验证。"));
  return detail;
}

function renderAssociatedGPUReports(owner, now) {
  const items = associatedGPUReports(owner);
  const ownerFreshness = observationFreshness(owner, now);
  const rows = items.map(item => {
    const freshness = observationFreshness(item, now);
    const label = ownerFreshness === "STALE" || freshness === "STALE" ? "观察过期" :
      ownerFreshness === "CURRENT" && freshness === "CURRENT" ? "观察有效" : "时间未验证";
    return [
      gpuReportName(item, owner),
      node("span", "mono", reportedQuantity(item, "capacity") ?? "—"),
      node("span", "mono", reportedQuantity(item, "allocatable") ?? "—"),
      label,
    ];
  });
  const result = panel("关联 GPU 资源上报", "同一 Node、版本与观察窗口 · 不代表 GPU 空闲数",
    ["扩展资源名", "Capacity（上报）", "Allocatable（上报）", "观察新鲜度"], rows,
    "没有符合关联证据的 GPU 上报；不代表节点没有 GPU。", true);
  result.classList.add("associated-reports");
  return result;
}

function renderNodeDetail(item, now) {
  const detail = node("section", "panel node-detail");
  detail.setAttribute("aria-label", "节点观测详情");
  const header = node("div", "panel-head");
  header.append(node("h2", "", "节点观测详情"));
  const close = node("button", "filter-button", "关闭详情");
  close.type = "button";
  close.id = "node-detail-close";
  close.addEventListener("click", () => {
    const trigger = nodeButtonID(item);
    state.selectedNode = null;
    renderTimed();
    ($(trigger) ?? $("record-query"))?.focus();
  });
  header.append(close);
  detail.append(header);
  const fields = node("div", "detail-grid");
  const primary = node("div", "evidence-stack");
  primary.append(evidenceField("节点名称", item.resource.name));
  primary.append(evidenceField("集群", item.resource.cluster_id));
  primary.append(node("div", "evidence-label", "当前观察状态"));
  primary.append(pill(item, now));
  fields.append(primary);
  const diagnostics = diagnosticCell(item, now);
  diagnostics.append(evidenceField("诊断说明（来源）", item.message));
  diagnostics.append(evidenceField("证据引用（如有）", item.evidence_ref));
  fields.append(diagnostics);
  fields.append(identityEvidence(item));
  fields.append(observationWindow(item));
  detail.append(fields);
  detail.append(renderAssociatedGPUReports(item, now));
  detail.append(note("仅关联同一项目、集群、Node UID、版本及观察窗口的资源上报；过期数值仅供追溯。证据引用未独立验证，不代表物理 GPU 身份或可用容量。"));
  return detail;
}

const nodeRecordLabels = ["节点", "集群", "状态", "诊断", "身份与来源", "观察窗口"];

function nodeRows(items, now) {
  return items.map((item) => [
    nodeName(item),
    node("span", "mono", item.resource?.cluster_id ?? "—"),
    pill(item, now),
    diagnosticCell(item, now),
    identityEvidence(item),
    observationWindow(item),
  ]);
}

function renderDashboard(root, now) {
  const nodes = clusterItems();
  const groups = groupReported(gpuItems());
  if (nodes.length > 0 || liveMode) {
    const snapshot = state.items;
    const counts = { AVAILABLE: 0, DEGRADED: 0, UNAVAILABLE: 0, UNKNOWN: 0, STALE: 0 };
    for (const item of nodes) counts[effectiveStatus(item, now)]++;
    const needsAttention = nodes.length - counts.AVAILABLE;
    const summary = node("section", "attention-summary" + (nodes.length && !needsAttention ? " healthy" : ""));
    summary.setAttribute("aria-labelledby", "dashboard-task-title");
    const message = node("div", "dashboard-task-message");
    const heading = node("h2", "", nodes.length === 0 ? "当前未观察到节点" : needsAttention ? needsAttention + " 个节点需要关注" : nodes.length + " 个节点 Ready 观察正常");
    heading.id = "dashboard-task-title";
    message.append(heading);
    message.append(node("p", "", "仅依据当前 Node 观察，不代表 GPU 物理设备健康。"));
    const actions = node("div", "dashboard-task-actions");
    function taskAction(id, label, className, page, status, focus, nodeGPU = "ALL") {
      const action = node("button", className, label);
      action.type = "button";
      action.id = id;
      action.addEventListener("click", () => {
        if (state.page !== "dashboard" || !state.loaded || state.failed || state.items !== snapshot ||
            action.disabled || action.isConnected === false || document.visibilityState === "hidden") return;
        resetDetails();
        state.page = page;
        recordFilters[page] = { ...newRecordFilter(), status, nodeGPU };
        renderTimed();
        $(focus).focus();
      });
      return action;
    }
    if (nodes.length > 0) actions.append(taskAction("node-attention-action", needsAttention ? "查看需关注节点" : "查看全部节点", "attention-action", "clusters", needsAttention ? "ATTENTION" : "ALL", "record-status"));
    if (nodes.length > 0) {
      const gpuNodes = currentGPUReportOwners(now).size;
      const gpuAction = taskAction("dashboard-gpu-nodes-action", "查看 GPU 上报节点（" + gpuNodes + "）", "refresh-btn", "clusters", "ALL", "record-node-gpu", "CURRENT");
      actions.append(gpuAction);
    }
    actions.append(taskAction("dashboard-gpu-action", "查看 GPU 资源上报", "refresh-btn", "gpus", "ALL", "record-resource"));
    if (liveMode) actions.append(taskAction("dashboard-gpu-reference-action", "查看本机 GPU 引用（可选）", "refresh-btn", "gpus", "ALL", "gpu-reference-action"));
    summary.append(message);
    summary.append(actions);
    if (needsAttention) {
      const breakdown = node("div", "dashboard-task-breakdown");
      for (const status of ["UNAVAILABLE", "DEGRADED", "UNKNOWN", "STALE"]) {
        const action = taskAction("node-attention-" + status, undefined, "attention-state", "clusters", status, "record-status");
        action.disabled = counts[status] === 0;
        action.append(node("span", "pill " + status, statusNames[status]));
        action.append(node("strong", "attention-count", counts[status]));
        action.setAttribute("aria-label", "查看" + statusNames[status] + "节点（" + counts[status] + " 条）");
        breakdown.append(action);
      }
      summary.append(breakdown);
    }
    root.append(summary);
  }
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
  root.append(panel("节点状态", source + preview, nodeRecordLabels, nodeRows(nodes.slice(0, recordPageSize), now), nodes.length ? undefined : recordEmptyState(false, "node", "节点状态"), true));
  root.append(note("注意：节点的 allocatable 是 Kubernetes 声明的可分配资源总量，不代表当前空闲 GPU；GPU 物理 UID、占用和释放状态需要独立证据。"));
}

function renderClusters(root, now) {
  const nodes = clusterItems();
  const cards = node("div", "card-grid");
  cards.append(metric("节点总量", nodes.length, liveMode ? "当前授权项目的 Node 对象" : "模拟的 Node 对象"));
  const ready = nodes.filter(item => effectiveStatus(item, now) === "AVAILABLE").length;
  cards.append(metric("Ready 节点", ready, "仅表示节点 Ready 观察"));
  cards.append(metric("需关注 / 不可用", nodes.length - ready, "包含 DEGRADED、UNKNOWN 与 STALE"));
  root.append(cards);
  if (recordFilters.clusters.nodeGPU === "CURRENT") {
    root.append(note("仅筛选具备当前有效、唯一同版本 GPU 资源上报关联的节点。上报数量可为零；未匹配或过期不代表没有 GPU。"));
  }
  const page = recordPage(nodes, now);
  if (state.selectedNode !== null) {
    const matching = nodes.filter(item => nodeIdentity(item) === state.selectedNode);
    if (matching.length === 1 && page.items.includes(matching[0])) root.append(renderNodeDetail(matching[0], now));
    else state.selectedNode = null;
  }
  const table = panel("集群节点", "只读 · 筛选仅影响明细", nodeRecordLabels, nodeRows(page.items, now), page.items.length ? undefined : recordEmptyState(page.hasRecords, "node", "集群节点"), true);
  appendRecordPageFooter(table, page, "集群节点");
  root.append(table);
  root.append(note("源数据缺失、过期或状态不明确时，界面会展示 UNKNOWN/STALE；不将未知状态默认渲染为正常。"));
}

const gpuReferenceMessages = {
  NOT_ENABLED: ["未启用或入口不可用", "此 Console 未提供 GPU 引用入口（404）。请管理员确认独立只读引用源的部署配置。"],
  FAILED: ["读取失败", "引用证据未能通过读取或格式校验；请管理员检查已绑定的 Node、命名空间及本地 PodResources 源。"],
  UNKNOWN: ["证据未知", "没有可验证的正向引用证据；不代表 GPU 空闲或引用数为零。"],
  STALE: ["证据过期", "引用证据超出有效窗口，未展示任何数量。"],
  CONFLICT: ["证据冲突", "Node 身份、版本或命名空间证据不一致，未展示任何数量。"],
  MATCHED_REFERENCES: ["引用已匹配", "下列正向引用记录并非物理设备数量；Claim 可能涉及零个或多个 GPU。"],
};

function renderGPUReferences(selectedReport) {
  const snapshot = state.items;
  const box = node("section", "panel gpu-reference-panel");
  box.setAttribute("aria-labelledby", "gpu-reference-title");
  const heading = node("div", "panel-head");
  const title = node("h2", "", "本机 GPU 引用摘要（可选）");
  title.id = "gpu-reference-title";
  heading.append(title);
  heading.append(node("span", "", "独立只读来源"));
  box.append(heading);
  const body = node("div", "gpu-reference-body");
  body.append(node("p", "", "仅限部署管理员绑定的一个 Node、命名空间及资源类型，与页面筛选无关。不能用于计算空闲 GPU、调度或释放。"));
  const result = liveGPUReferences;
  const status = node("div", "gpu-reference-result");
  status.setAttribute("role", "status");
  if (result) {
    const [label, hint] = gpuReferenceMessages[result.state];
    status.append(node("strong", "", label));
    status.append(node("p", "", hint));
    status.append(node("p", "", "仅为本次读取结果；下一次自动或手动刷新会清除，不会自动读取引用。"));
    if (result.state === "MATCHED_REFERENCES") {
      const counts = node("div", "gpu-reference-counts");
      counts.append(metric("同资源插件引用", result.plugin, "仅为引用记录"));
      counts.append(metric("命名空间 Claim 引用", result.claim, "不等同于设备数量"));
      status.append(counts);
    }
  } else {
    status.append(node("strong", "", "尚未读取本次快照的引用"));
    status.append(node("p", "", "点击读取一次；结果在下一次自动或手动刷新、会话失效或退出时清除。"));
  }
  body.append(status);
  const action = node("button", "refresh-btn session-primary", "读取 GPU 引用");
  action.id = "gpu-reference-action";
  action.type = "button";
  action.addEventListener("click", async () => {
    if (liveBusy || state.page !== "gpus" || state.failed || !state.loaded ||
        state.items !== snapshot || action.isConnected === false ||
        document.visibilityState === "hidden") return;
    await runLiveAction("references");
    if (state.page === "gpus" && document.visibilityState !== "hidden" && document.activeElement === document.body) {
      ($("gpu-reference-action") ?? $("refresh")).focus();
    }
  });
  const actions = node("div", "gpu-reference-actions");
  actions.append(action);
  // A return target exists only while the currently rendered selection is
  // valid. The independent summary never carries a selected record identity.
  if (selectedReport) {
    const back = node("button", "filter-button", "返回 GPU 上报详情");
    back.type = "button";
    back.id = "gpu-reference-return";
    back.addEventListener("click", () => {
      if (state.page !== "gpus" || !state.loaded || state.failed || state.items !== snapshot ||
          state.selectedGPUReport !== selectedReport || back.isConnected === false ||
          document.visibilityState === "hidden") return;
      $("gpu-detail-reference-action")?.focus();
    });
    actions.append(back);
  }
  body.append(actions);
  const guide = node("details", "gpu-offline-guide");
  guide.id = "gpu-offline-guide";
  guide.open = offlineGuideOpen;
  guide.addEventListener("toggle", () => {
    if (state.page === "gpus" && state.loaded && !state.failed && state.items === snapshot &&
        guide.isConnected !== false && document.visibilityState !== "hidden") offlineGuideOpen = guide.open;
  });
  const summary = node("summary", "", "离线物理指标与 Pod 证据（管理员）");
  summary.id = "gpu-offline-guide-toggle";
  guide.append(summary);
  const instructions = node("div", "gpu-offline-instructions");
  instructions.append(node("p", "", "命令不使用当前页面的节点、资源名或筛选参数。"));
  instructions.append(node("p", "", "仅在独立核验的授权 NVIDIA 节点上，按安装包 README 配置可信采集器、固定 Node 身份和最小只读权限，并创建仅自己可访问的 0700 报告目录、设置 reports 变量后执行："));
  for (const [label, command] of [
    ["物理指标与 Node 观察窗口", 'scripts/save-gpu-observation.sh --observe-node-nvidia --html "$reports/node-observation.html"'],
    ["追加批准命名空间的 Pod 引用（需本地 kubelet socket）", 'scripts/save-gpu-observation.sh --observe-node-gpu --html "$reports/scoped-node-gpu.html"'],
  ]) {
    const entry = node("div", "gpu-offline-command");
    entry.append(node("strong", "", label));
    entry.append(node("code", "", command));
    instructions.append(entry);
  }
  instructions.append(node("p", "", "在可信主机本地打开报告。浏览器不执行命令、不接收凭据、不上传报告；报告不证明物理归属、空闲容量或 Pod 与 GPU 的实际映射。"));
  guide.append(instructions);
  body.append(guide);
  box.append(body);
  return box;
}

function renderGPUs(root, now) {
  const items = gpuItems();
  renderGPUComparison(root, items, now);
  const groups = groupReported(items);
  const cards = node("div", "card-grid");
  cards.append(metric("GPU 扩展资源类型", groups.has(null) ? "数据不完整" : groups.size, "按扩展资源名称去重"));
  cards.append(metric("Node 上报 Capacity", aggregateReported(groups, "capacity", now), "节点声明总量 · 非可用卡数"));
  cards.append(metric("Node 上报 Allocatable", aggregateReported(groups, "allocatable", now), "不代表空闲 GPU · 未扣除运行中 Pod 的占用"));
  root.append(cards);
  const page = recordPage(items, now);
  if (!state.selectedGPUReport || !page.items.includes(state.selectedGPUReport)) {
    state.selectedGPUReport = null;
    state.selectedGPUKey = null;
  }
  if (liveMode) root.append(renderGPUReferences(state.selectedGPUReport));
  renderReportedGroups(root, groups, now);
  if (state.selectedGPUReport) root.append(renderGPUDetail(state.selectedGPUReport, now));
  const rows = page.items.map((item) => {
    const diagnostics = diagnosticCell(item, now);
    diagnostics.append(evidenceField("上报数量核对", comparisonText(item, now)));
    return [
      gpuReportName(item),
      node("span", "mono", item.resource?.name?.split("/")[0] ?? "—"),
      identityEvidence(item),
      node("span", "mono", reportedQuantity(item, "capacity") ?? "—"),
      node("span", "mono", reportedQuantity(item, "allocatable") ?? "—"),
      gpuStatusCell(item, now),
      diagnostics,
      observationWindow(item),
    ];
  });
  const table = panel("GPU 资源记录", "观察有效不代表设备健康 · 原始上报不是设备清单或使用率", ["资源名", "节点", "身份与来源", "容量", "Allocatable", "观察新鲜度", "诊断", "观察窗口"], rows, page.items.length ? undefined : recordEmptyState(page.hasRecords, "gpu", "GPU 资源记录"), true);
  appendRecordPageFooter(table, page, "GPU 资源记录");
  root.append(table);
  root.append(note("该视图不包含 PCIe 拓扑、HBM、GPU 使用率、物理设备 UID 或 GPU RELEASED。引入真实 DRA/HAMi 证据前，不得用于成本 FINAL。"));
}

const liveRecoveryViews = {
  "signed-out": ["登录后查看资源", "使用管理员账号登录，仅查看当前授权项目的资源观察。", "前往登录", "login"],
  credentials: ["检查登录凭据", "确认管理员用户名，并重新输入密码。", "返回登录", "login"],
  throttled: ["请稍后再试", "服务已限制登录频率，请等待后再输入密码，避免连续提交。", "返回登录", "login"],
  login: ["登录未确认", "确认 Console 服务和网络连接后，再重新登录。", "返回登录", "login"],
  "session-unconfirmed": ["Console 会话未确认", "本次会话未通过验证，Node 数据源状态未知。请重新读取；如果仍失败，请检查 Console 服务和浏览器会话，不要先修改 Kubernetes 凭据或 RBAC。", "重新读取", "refresh"],
  upstream: ["数据读取未完成", "先重新读取。如果仍失败，请管理员检查 Console 到 Kubernetes API 的连接、CA、凭据文件和 Node 读取权限。", "重新读取", "refresh"],
  "response-limit": ["清单超过 Console 显示上限", "本次清单超过 1,000 条观察或 1 MiB 响应上限，未显示部分数据。请管理员核对启动参数 -gpu-resources 是否仅包含所需资源名。Node 在线预检成功不代表清单可显示；请勿扩大权限或绕过限制。调整后重新读取。", "重新读取", "refresh"],
  "source-credentials": ["集群凭据文件异常", "请管理员检查 Console 的 ServiceAccount Token 文件是否存在、可读且格式正确。修复文件后重新读取，无需在网页输入集群凭据。", "重新读取", "refresh"],
  "source-authentication": ["Kubernetes 身份验证失败", "请管理员核对 ServiceAccount Token 的有效期及 audience，按集群策略轮换凭据后重新读取。无需重新输入 Console 密码。", "重新读取", "refresh"],
  "source-permission": ["Kubernetes 读取权限不足", "请管理员核对当前 ServiceAccount 的 RBAC 绑定及 list Node 读取权限。不要扩大为集群管理员权限；修复后重新读取。", "重新读取", "refresh"],
  "source-unavailable": ["Kubernetes API 暂不可用", "请管理员检查配置的 HTTPS API 地址、网络连通性、CA 信任和上游服务状态，再重新读取。", "重新读取", "refresh"],
  "source-invalid": ["观察证据无法验证", "请管理员检查 Node 上报的身份、版本、资源数量和观察时间是否完整一致。未通过验证的数据不会展示。", "重新读取", "refresh"],
  logout: ["确认退出登录", "页面数据已清除。请重试退出以确认服务端会话已撤销。", "重试退出", "logout"],
};

const sourceRecoveryByReason = {
  SOURCE_CREDENTIALS: "source-credentials",
  SOURCE_AUTHENTICATION: "source-authentication",
  SOURCE_PERMISSION: "source-permission",
  SOURCE_UNAVAILABLE: "source-unavailable",
  SOURCE_INVALID: "source-invalid",
};

// This is evidence from the current browser read, not the result of an
// independently executed CLI preflight. A generic failure or invalidated
// session must never retain a positive check from an older snapshot.
function liveSourceReason() {
  return Object.keys(sourceRecoveryByReason).find(reason => sourceRecoveryByReason[reason] === liveRecovery);
}

function syncLiveConnectionChecks() {
  if (!liveMode) return;
  const update = (id, label, kind) => {
    $(id).textContent = label;
    $(id).className = "connection-step-state " + kind;
  };
  if (state.loaded && !state.failed) {
    update("session-check", "已校验", "verified");
    update("node-source-check", state.items.length === 0 ? "读取成功 · 空清单" : "读取成功", "verified");
  } else if (liveSourceReason()) {
    // The source diagnostic is only returned after the second session fence.
    update("session-check", "已校验", "verified");
    update("node-source-check", "读取失败", "error");
  } else if (liveRecovery === "response-limit") {
    // The bounded API response failed, not necessarily the Node source.
    // The same session fence protects this diagnostic.
    update("session-check", "已校验", "verified");
    update("node-source-check", "清单超限", "error");
  } else if (!state.loaded) {
    update("session-check", "验证中", "waiting");
    update("node-source-check", "待验证", "waiting");
  } else {
    update("session-check", liveRecovery === "signed-out" ? "需登录" : "未确认", "waiting");
    update("node-source-check", "未确认", "waiting");
  }
}

function renderLiveRecovery(root) {
  const [title, hint, label, action] = liveRecoveryViews[liveRecovery];
  const panel = node("section", "recovery-panel");
  panel.setAttribute("aria-labelledby", "live-recovery-title");
  const heading = node("h2", "", title);
  heading.id = "live-recovery-title";
  panel.append(heading);
  panel.append(node("p", "recovery-status", $("connection").textContent + " 没有模拟数据回退。"));
  panel.append(node("p", "recovery-hint", hint));
  const reason = liveSourceReason();
  if (reason || liveRecovery === "upstream") {
    const guide = node("aside", "preflight-guide");
    guide.setAttribute("aria-label", "管理员排查步骤");
    if (reason) {
      const diagnostic = node("p");
      diagnostic.append(node("span", "", "诊断码："));
      diagnostic.append(node("code", "", reason));
      guide.append(diagnostic);
      guide.append(node("p", "", "本次 Console 会话已校验。请修复 Node 数据源，无需重新登录。"));
    }
    const command = node("p");
    command.append(node("span", "", "在 Console 主机上，以原启动参数追加 "));
    command.append(node("code", "", "-check-node-source"));
    command.append(node("span", "", "，验证只读 Node 数据源（不会启动监听）。"));
    guide.append(command);
    guide.append(node("p", "", "预检成功后返回此页重新读取；它不验证浏览器会话或物理 GPU。请勿在网页中输入集群凭据。"));
    panel.append(guide);
  }
  const button = node("button", "refresh-btn session-primary", label);
  button.id = "live-recovery-action";
  button.type = "button";
  button.addEventListener("click", async () => {
    if (liveBusy || document.visibilityState === "hidden") return;
    if (action === "login") {
      ($("username").value?.trim() ? $("password") : $("username")).focus();
      return;
    }
    const page = state.page;
    if (action === "refresh") await refresh();
    else await runLiveAction("logout");
    // The recovery button is replaced during the request. Restore keyboard
    // focus only if nothing else acquired it while that request was pending.
    if (document.visibilityState !== "hidden" && state.page === page && document.activeElement === document.body) {
      ($("live-recovery-action") ?? $(action === "refresh" ? "refresh" : "logout")).focus();
    }
  });
  panel.append(button);
  root.append(panel);
}

function render(now) {
  syncLiveConnectionChecks();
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
    if (liveMode && state.failed && liveRecovery) {
      renderLiveRecovery(root);
      return;
    }
    root.append(node("div", "empty-state", state.failed ?
      (liveMode ? $("connection").textContent + " 没有模拟数据回退。" : "无法读取本地 Demo 数据。请检查本地演示服务后重试。") : "正在加载观察数据…"));
    return;
  }
  if (state.page !== "gpus") offlineGuideOpen = false;
  if (state.page === "dashboard") renderDashboard(root, now);
  else if (state.page === "clusters") renderClusters(root, now);
  else renderGPUs(root, now);
}

// Repaint age-sensitive controls at the next observation boundary. This is
// only a DOM update: a local clock never substitutes for a successful fetch.
function renderTimed(preserveViewport = false) {
  if (freshnessTimer !== null) clearTimeout(freshnessTimer);
  freshnessTimer = null;
  const startedAt = Date.now();
  const activeID = document.activeElement?.id;
  const samePage = renderedPage === state.page;
  const sameSnapshot = renderedItems === state.items;
  const viewFocus = typeof activeID === "string" &&
    (/^(node-record-|gpu-report-|gpu-group-|gpu-comparison-|record-table-|record-bottom-|record-empty-|node-attention-)/.test(activeID) ||
      ["node-detail-close", "gpu-detail-close", "gpu-owner-link", "gpu-detail-reference-action", "gpu-reference-return", "gpu-offline-guide-toggle", "dashboard-gpu-action", "dashboard-gpu-nodes-action", "dashboard-gpu-reference-action"].includes(activeID) ||
      // This optional read button is rebuilt by passive age updates too.
      // A request or session change must instead use its own focus lifecycle.
      (activeID === "gpu-reference-action" && preserveViewport && sameSnapshot));
  // Only passive, same-snapshot repaints retain table scroll. Explicit
  // filters/page switches and new/denied snapshots must not inherit positions
  // or index-based focus that belonged to a different record.
  const scroll = preserveViewport && samePage && sameSnapshot
    ? Array.from($("view").querySelectorAll?.(".table-wrap") ?? [], table => [table.id, table.scrollLeft])
    : [];
  // One presentation time for the whole frame, even if expiry occurs mid-render.
  render(startedAt);
  renderedPage = state.page;
  renderedItems = state.items;
  for (const [id, left] of scroll) {
    const table = $(id);
    if (table) table.scrollLeft = left;
  }
  if (samePage && document.visibilityState !== "hidden") {
    const replacement = viewFocus && sameSnapshot ? $(activeID) : null;
    if (replacement && !replacement.disabled && replacement.tabIndex !== -1) {
      replacement.focus({ preventScroll: true });
    } else if (viewFocus || (activeID?.startsWith("record-") && $("record-filter").hidden)) {
      const attentionFallback = sameSnapshot && activeID?.startsWith("node-attention-") ? $("node-attention-action") : null;
      const fallback = attentionFallback ?? ($("record-filter").hidden
        ? Array.from(document.querySelectorAll("[data-page]")).find(button => button.dataset.page === state.page)
        : $("record-query"));
      fallback?.focus({ preventScroll: true });
    }
  }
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
    freshnessTimer = setTimeout(() => renderTimed(true), delay);
  }
}

// Shared transport contract; the Demo entry point below always selects demo.
// A future authenticated Live entry point must opt in explicitly. Never fall
// back to demo when a live request or its session fence fails.
class ConsoleHTTPError extends Error {
  constructor(path, status, recovery = null) {
    super("console request failed");
    this.path = path;
    this.status = status;
    this.recovery = recovery;
  }
}

class ConsoleSessionError extends Error {}

// Leave room for the server's 30s write deadline. The browser signal also
// covers response-body reads and lets a stalled request unlock the controls.
// Never automatically retry an authentication mutation.
const consoleRequestTimeoutMs = 35000;

async function readObservationSnapshot(mode, fetcher = fetch, onSession = null, onReferences = null) {
  if (mode !== "demo" && mode !== "live") throw new Error("unknown observation mode");
  const read = async (path) => {
    const response = await fetcher(path, {
      cache: "no-store", credentials: "same-origin", redirect: "error",
      signal: AbortSignal.timeout(consoleRequestTimeoutMs),
      headers: { Accept: "application/json" },
    });
    if (!response.ok) {
      let recovery = null;
      // Only the authenticated Live observation endpoint may supply a known
      // diagnostic category. Never use its message or arbitrary reason text.
      if (mode === "live" && path === "/api/v1/observations" && response.status === 502) {
        try {
          const failure = await response.json();
          if (failure?.code === "OBSERVATION_TOO_LARGE") {
            recovery = "response-limit";
          } else if (failure?.code === "OBSERVATION_SOURCE_FAILED" && typeof failure.reason_code === "string" &&
              Object.hasOwn(sourceRecoveryByReason, failure.reason_code)) {
            recovery = sourceRecoveryByReason[failure.reason_code];
          }
        } catch { /* Unrecognized error bodies remain a generic denial. */ }
      }
      throw new ConsoleHTTPError(path, response.status, recovery);
    }
    return response.json();
  };
  const sessionFence = async () => {
    let session;
    try {
      session = await read("/api/v1/console/session");
    } catch (error) {
      // Preserve HTTP 401 for the signed-out path. Transport and decoding
      // failures here are session failures, not Kubernetes source evidence.
      if (error instanceof ConsoleHTTPError) throw error;
      throw new ConsoleSessionError("console session unreadable");
    }
    if (session?.authenticated !== true || typeof session.project_id !== "string" ||
        !session.project_id || session.project_id.trim() !== session.project_id ||
        typeof session.csrf_token !== "string" || !session.csrf_token ||
        session.csrf_token.trim() !== session.csrf_token) {
      throw new ConsoleSessionError("unverified console session");
    }
    // The existing CSRF value is unique per session. Keep it in this call only;
    // it is not returned in the observation payload or persisted in the UI.
    return { project: session.project_id, token: session.csrf_token };
  };
  const before = mode === "live" ? await sessionFence() : null;
  if (before && onSession) {
    // Compare session continuity across refreshes using a one-way, in-memory
    // marker. The random CSRF token itself stays inside this call; the marker
    // is not a credential, is never sent, and is cleared on invalidation.
    const bytes = new TextEncoder().encode(JSON.stringify([before.project, before.token]));
    const digest = await crypto.subtle.digest("SHA-256", bytes);
    onSession(Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, "0")).join(""));
  }
  let payload;
  try {
    payload = await read("/api/v1/observations");
  } catch (error) {
    // A source diagnosis is available only to the same verified session
    // that initiated the read. A changed/revoked session cannot inherit it.
    if (before && error instanceof ConsoleHTTPError && error.recovery) {
      const after = await sessionFence();
      if (after.project !== before.project || after.token !== before.token) {
        throw new ConsoleSessionError("console session or scope changed");
      }
    }
    throw error;
  }
  if (payload?.data_mode !== mode || !Array.isArray(payload.items) ||
      typeof payload.generated_at !== "string" || !Number.isFinite(Date.parse(payload.generated_at)) ||
      !payload.items.every(item => item && typeof item === "object" && !Array.isArray(item) &&
        item.resource && typeof item.resource === "object" && !Array.isArray(item.resource) &&
        (item.resource.kind === "Node" || item.resource.kind === "NodeGPUResource") &&
        typeof item.resource.name === "string" && item.resource.name.trim() !== "" &&
        typeof item.observed_at === "string" && typeof item.expires_at === "string" &&
        (mode === "demo" ? item.source === "synthetic/demo"
          : item.source === "kubernetes/core/v1/node.status" && item.project_id === before.project))) {
    throw new Error("unsafe observation shape, source, mode or scope");
  }
  if (mode === "live") {
    // An explicit reference read shares the before/after session fence with
    // fresh Node observations. Do not retain the optional result if it fails.
    const references = onReferences ? await readGPUReferences(fetcher) : null;
    const after = await sessionFence();
    if (after.project !== before.project || after.token !== before.token) {
      throw new ConsoleSessionError("console session or scope changed");
    }
    if (onReferences) onReferences(references);
  }
  return payload;
}

// Browser session operations use only existing same-origin endpoints.
// Never persist credentials, cookies, CSRF values or observation snapshots.
async function consoleRequest(path, options = {}, fetcher = fetch) {
  const response = await fetcher(path, {
    ...options, cache: "no-store", credentials: "same-origin", redirect: "error",
    signal: AbortSignal.timeout(consoleRequestTimeoutMs),
    headers: { Accept: "application/json", ...options.headers },
  });
  if (!response.ok) throw new ConsoleHTTPError(path, response.status);
  return response;
}

// Only the bounded public state/count contract is allowed into the UI.
async function readGPUReferences(fetcher) {
  try {
    const payload = await (await consoleRequest("/api/v1/gpu-references", {}, fetcher)).json();
    if (!payload || typeof payload !== "object" || Array.isArray(payload)) return { state: "FAILED" };
    if (["UNKNOWN", "STALE", "CONFLICT"].includes(payload.state) && Object.keys(payload).length === 1) {
      return { state: payload.state };
    }
    const counts = payload.counts;
    if (payload.state === "MATCHED_REFERENCES" && Object.keys(payload).length === 2 &&
        counts && typeof counts === "object" && Object.keys(counts).length === 2) {
      const plugin = counts.same_resource_plugin_references;
      const claim = counts.namespace_claim_references;
      if (Number.isInteger(plugin) && Number.isInteger(claim) && plugin >= 0 && claim >= 0 &&
          plugin + claim > 0 && plugin + claim <= 65536) return { state: payload.state, plugin, claim };
    }
    return { state: "FAILED" };
  } catch (error) {
    return { state: error instanceof ConsoleHTTPError && error.status === 404 ? "NOT_ENABLED" : "FAILED" };
  }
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
let liveSessionMarker = null;

function clearLive(message, { pending = false, neutral = false, recovery = null } = {}) {
  const failed = !pending;
  liveRecovery = recovery;
  liveGPUReferences = null;
  if (failed) { liveSessionMarker = null; resetRecordFilters(); resetDetails(); }
  state.selectedGPUReport = null;
  state.items = [];
  state.generatedAt = "";
  state.loaded = failed;
  state.failed = failed;
  $("connection").textContent = message;
  $("connection").classList.toggle("error", failed && !neutral);
  $("connection").classList.toggle("waiting", pending || neutral);
  $("source").textContent = "未验证";
  $("observed").textContent = "—";
  renderTimed();
}

function liveControls(action) {
  for (const id of ["login", "logout", "refresh"]) {
    $(id).disabled = liveBusy;
  }
  // A periodic read must not blur a credential field or interrupt typing.
  // Keep submissions serialized; only a real auth transition locks inputs.
  for (const id of ["username", "password"]) {
    $(id).disabled = liveBusy && action !== "refresh";
  }
}

async function runLiveAction(action) {
  if (liveBusy) return;
  liveBusy = true;
  const epoch = ++liveEpoch;
  let loginPending = action === "login";
  const inventoryRead = action === "refresh" || action === "references";
  if (!inventoryRead) { liveSessionMarker = null; resetRecordFilters(); resetDetails(); }
  // A loading state must not render even empty success metrics.
  clearLive("正在验证 Live 会话…", { pending: true });
  liveControls(inventoryRead ? "refresh" : action);
  try {
    if (action === "login") {
      const username = $("username").value;
      const password = $("password").value;
      $("password").value = "";
      await liveLogin(username, password);
      loginPending = false;
    }
    if (action === "logout") {
      $("password").value = "";
      livePaused = true;
      await liveLogout();
      if (epoch === liveEpoch) clearLive("已退出登录", { neutral: true, recovery: "signed-out" });
      return;
    }
    let marker = null, references = null;
    const payload = await readObservationSnapshot("live", fetch, sessionMarker => {
      marker = sessionMarker;
      if (epoch !== liveEpoch || document.visibilityState === "hidden") return;
      if (liveSessionMarker !== null && liveSessionMarker !== marker) {
        // A different session may have been established by another tab.
        // Withdraw old local choices before requesting the new observations,
        // even when the project and resource identities are unchanged.
        resetRecordFilters();
        resetDetails();
        renderTimed();
      }
    }, action === "references" ? result => { references = result; } : null);
    if (epoch !== liveEpoch || document.visibilityState === "hidden") return;
    liveSessionMarker = marker;
    liveGPUReferences = references;
    replaceObservationItems(payload.items);
    state.generatedAt = payload.generated_at;
    state.loaded = true;
    state.failed = false;
    $("connection").textContent = "Live 数据已验证";
    $("connection").classList.remove("error", "waiting");
    $("source").textContent = "Kubernetes Node.status";
    $("observed").textContent = timeLabel(payload.generated_at);
    renderTimed();
  } catch (error) {
    if (epoch !== liveEpoch) return;
    if (action === "logout") {
      clearLive("退出未确认，数据已清除。请重试退出。", { recovery: "logout" });
    } else if (loginPending) {
      // Do not automatically restore a previous session after a failed login,
      // or replace the actionable error with a background polling message.
      livePaused = true;
      const status = error instanceof ConsoleHTTPError && error.path === "/api/v1/console/login" ? error.status : null;
      clearLive(status === 401 ? "登录失败，用户名或密码不正确。请重试。"
        : status === 429 ? "登录请求过于频繁，请稍后重试。"
        : "登录未确认，请检查服务连接后重试。", {
          recovery: status === 401 ? "credentials" : status === 429 ? "throttled" : "login",
        });
    } else if (error instanceof ConsoleHTTPError && error.path === "/api/v1/console/session" && error.status === 401) {
      // A denied session is a normal signed-out state. Explicit login or
      // refresh can recheck it; do not repeatedly lock the sign-in UI.
      livePaused = true;
      clearLive("未登录或会话已过期，请登录。", { neutral: true, recovery: "signed-out" });
    } else if (error instanceof ConsoleSessionError ||
        (error instanceof ConsoleHTTPError && error.path === "/api/v1/console/session")) {
      clearLive("Console 会话读取或验证失败，请刷新重试。", { recovery: "session-unconfirmed" });
    } else {
      clearLive("Live 数据读取或验证失败，请刷新重试。", {
        recovery: error instanceof ConsoleHTTPError && error.recovery ? error.recovery : "upstream",
      });
    }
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
  // A paused, failed state already contains no data or filters. Keep its
  // explicit retry guidance: resumeLive intentionally will not poll it.
  if (livePaused && state.failed) return;
  if (livePaused) {
    clearLive("退出未确认，数据已清除。请重试退出。", { recovery: "logout" });
  } else {
    clearLive("Live 数据已清除，返回页面后重新验证。", { neutral: true });
  }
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
    replaceObservationItems(payload.items);
    state.generatedAt = payload.generated_at;
    state.loaded = true;
    state.failed = false;
    $("connection").textContent = "本地模拟数据已就绪";
    $("source").textContent = "synthetic/demo";
    $("observed").textContent = timeLabel(payload.generated_at);
  } catch {
    // Do not retain a green view after an error or silently reuse stale data.
    resetRecordFilters();
    resetDetails();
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
    resetDetails();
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
  const choices = state.page === "gpus" ? gpuStatusOptions : nodeStatusOptions;
  if (!choices.some(([value]) => value === status)) return;
  filter.status = status;
  filter.page = 0;
}));
$("record-node-gpu").addEventListener("change", () => {
  if (state.page !== "clusters" || !state.loaded || state.failed) return;
  changeRecordFilter(filter => {
    filter.nodeGPU = $("record-node-gpu").value === "CURRENT" ? "CURRENT" : "ALL";
    filter.page = 0;
  });
});
$("record-resource").addEventListener("change", () => {
  if (state.page !== "gpus" || !state.loaded || state.failed) return;
  const value = $("record-resource").value;
  if (value === absentResourceOption) return;
  const name = value === invalidResourceOption ? null : value;
  if (name !== "" && !gpuItems().some(item => reportedResourceName(item) === name)) return;
  changeRecordFilter(filter => {
    filter.resourceName = name;
    filter.page = 0;
  });
});
$("record-comparison").addEventListener("change", () => {
  if (state.page !== "gpus" || !state.loaded || state.failed) return;
  changeRecordFilter(filter => {
    const value = $("record-comparison").value;
    filter.comparison = comparisonKinds.has(value) ? value : "ALL";
    filter.page = 0;
  });
});
$("record-reset").addEventListener("click", () => changeRecordFilter(filter => {
  Object.assign(filter, newRecordFilter());
}));
$("record-prev").addEventListener("click", () => changeRecordFilter(filter => { filter.page--; }));
$("record-next").addEventListener("click", () => changeRecordFilter(filter => { filter.page++; }));
$("refresh").addEventListener("click", refresh);
document.addEventListener("visibilitychange", () => {
  if (!liveMode) {
    if (document.visibilityState === "visible") renderTimed(true);
    return;
  }
  if (document.visibilityState === "hidden") invalidateLive();
  else void resumeLive();
});
if (liveMode) {
  $("login-form").addEventListener("submit", (event) => {
    // Keep native validation and Enter submission, but never navigate or
    // serialize credentials into a form request. CSP also forbids form actions.
    event.preventDefault();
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
