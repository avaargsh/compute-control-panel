import { useEffect, useRef, useState, type FormEvent } from "react";
import { flushSync } from "react-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ConsoleAPIError,
  fetchDemoSnapshot,
  fetchLiveSnapshot,
  loginConsole,
  logoutConsole,
} from "./api";
import {
  deriveDisplayStatus,
  deriveFreshness,
  nextFreshnessDelay,
  deriveGPUReportEvidence,
  observationIdentity,
  type ObservationItem,
  type ObservationSnapshot,
  type ObservationStatus,
} from "./observation";

import { workloadAccess } from "./workload-access";
import { SetupDiagnostics } from "./SetupDiagnostics";
import { GPUReferencePanel } from "./GPUReferencePanel";
import { HostInventoryReader } from "./HostInventoryReader";
import { hasAmbiguousNodeIdentity, relatedGPUReports, relatedNodeForGPUReport } from "./node-detail";
import { selectResourceRows, observationSearchFields, observationFacetOptions, resourcePageSizes, defaultResourcePageSize } from "./resource-list";
import { resolveConsoleMode, type ConsoleMode } from "./console-mode";
import { parseRFC3339Nano } from "./timestamp";

type Page = "dashboard" | "clusters" | "gpus" | "workloads" | "setup";
type ThemePreference = "system" | "light" | "dark";

const statusSymbols: Record<ObservationStatus, string> = {
  AVAILABLE: "✓", DEGRADED: "!", UNAVAILABLE: "×", UNKNOWN: "?", STALE: "◷",
};
interface SnapshotEnvelope {
  snapshot: ObservationSnapshot;
  session?: { project_id: string; marker: string };
}
interface LoginInput {
  username: string;
  password: string;
}

const statusLabels: Record<ObservationStatus, string> = {
  AVAILABLE: "来源报告正常",
  DEGRADED: "需关注",
  UNAVAILABLE: "来源报告不可用",
  UNKNOWN: "未验证",
  STALE: "观察过期",
};

function formatTime(value: string): string {
  if (!parseRFC3339Nano(value)) return "时间未验证";
  const time = Date.parse(value);
  return new Intl.DateTimeFormat("zh-CN", {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  }).format(new Date(time));
}

function StatusBadge({ item }: { item: ObservationItem }) {
  const status = deriveDisplayStatus(item, new Date());
  return (
    <span className={"badge status-badge badge-" + status.toLowerCase()} title={statusLabels[status]}>
      <span className="status-symbol" aria-hidden="true">{statusSymbols[status]}</span>
      {statusLabels[status]}
    </span>
  );
}

function MetricCard({ label, value, hint, action }: {
  label: string;
  value: string | number;
  hint: string;
  action?: { label: string; onClick: () => void };
}) {
  return (
    <article className="metric-card">
      <span className="metric-label">{label}</span>
      <strong className="metric-value">{value}</strong>
      <span className="metric-hint">{hint}</span>
      {action && (
        <button type="button" className="secondary-button" onClick={action.onClick}>
          {action.label}
        </button>
      )}
    </article>
  );
}

function LoginPanel({
  pending,
  error,
  onSubmit,
}: {
  pending: boolean;
  error?: string;
  onSubmit: (input: LoginInput) => Promise<void>;
}) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const input = { username, password };
    setPassword("");
    await onSubmit(input);
  }

  return (
    <section className="login-panel" aria-labelledby="login-title">
      <div className="login-mark" aria-hidden="true">CCP</div>
      <p className="eyebrow">SECURE CONSOLE SESSION</p>
      <h1 id="login-title">管理员登录</h1>
      <p className="muted">
        使用服务端预配置的管理员账户。租户与项目范围由服务端绑定，浏览器不提交授权范围。
      </p>
      <form onSubmit={(event) => void submit(event)} className="login-form">
        <label>
          用户名
          <input
            autoComplete="username"
            maxLength={256}
            required
            value={username}
            onChange={(event) => setUsername(event.target.value)}
          />
        </label>
        <label>
          密码
          <input
            autoComplete="current-password"
            maxLength={72}
            required
            type="password"
            value={password}
            onChange={(event) => setPassword(event.target.value)}
          />
        </label>
        {error && <p className="inline-error" role="alert">{error}</p>}
        <button className="primary-button" disabled={pending} type="submit">
          {pending ? "正在验证…" : "登录并读取授权资源"}
        </button>
      </form>
      <p className="security-note">
        会话使用 HttpOnly Cookie；页面不会读取、保存或导出会话凭据。
      </p>
    </section>
  );
}

function ErrorPanel({ error, onRetry }: { error: Error; onRetry: () => void }) {
  const code = error instanceof ConsoleAPIError ? error.code : "UNKNOWN";
  const message = code === "FORBIDDEN"
    ? "当前管理员没有读取该项目资源的权限。"
    : code === "OBSERVATION_CONFLICT"
      ? "观察数据存在重复资源身份冲突，整份快照已隔离。"
      : code === "OBSERVATION_INVALID" || code === "SESSION_CHANGED" || code === "SESSION_UNVERIFIED" || code === "SESSION_FINGERPRINT_UNAVAILABLE"
        ? "数据来源、项目范围或会话校验未通过。"
        : code === "TRANSPORT_FAILED"
          ? "连接断开、超时或暂时不可达。请检查控制台与服务连接，再重新验证。旧数据不会显示为正常。"
          : code === "RATE_LIMITED"
            ? "服务暂时限制了请求频率。请稍后重新验证。"
            : code === "HTTP_ERROR"
              ? "数据源返回 HTTP 错误。请查看服务状态与诊断代码后重新验证。"
              : "无法验证当前数据源。旧数据不会继续显示为正常。";

  return (
    <section className="error-panel" role="alert">
      <span className="error-kicker">READ VERIFICATION FAILED</span>
      <h2>当前数据不可用</h2>
      <p>{message}</p>
      <p className="error-code">诊断代码：{code}</p>
      <button className="secondary-button" onClick={onRetry} type="button">重新验证</button>
    </section>
  );
}

function EmptyState({ children }: { children: string }) {
  return <div className="empty-state">{children}</div>;
}

function Dashboard({ snapshot, onNavigate }: {
  snapshot: ObservationSnapshot;
  onNavigate: (page: "clusters" | "gpus") => void;
}) {
  const nodes = snapshot.items.filter((item) => item.resource.kind === "Node");
  const gpuReports = snapshot.items.filter((item) => item.resource.kind === "NodeGPUResource");
  const clusters = new Set(snapshot.items.map((item) => item.resource.cluster_id));
  const attention = snapshot.items.filter((item) => deriveDisplayStatus(item, new Date()) !== "AVAILABLE").length;

  return (
    <>
      <section className="metric-grid" aria-label="资源摘要">
        <MetricCard label="集群" value={clusters.size} hint="当前授权快照中的集群标识"
          action={{ label: "查看集群", onClick: () => onNavigate("clusters") }} />
        <MetricCard label="节点" value={nodes.length} hint="Kubernetes Node 观察记录"
          action={{ label: "查看节点", onClick: () => onNavigate("clusters") }} />
        <MetricCard label="GPU 资源上报" value={gpuReports.length} hint="Node.status 扩展资源记录"
          action={{ label: "查看 GPU 资源上报", onClick: () => onNavigate("gpus") }} />
        <MetricCard label="需关注 / 未验证" value={attention} hint="不代表物理设备故障数量" />
      </section>
      <section className="panel">
        <div className="panel-heading">
          <div>
            <h2>观察快照</h2>
            <p>服务端生成时间与来源信息</p>
          </div>
          <span className="mono">{formatTime(snapshot.generated_at)}</span>
        </div>
        <div className="snapshot-facts">
          <div><span>数据模式</span><strong>{snapshot.data_mode.toUpperCase()}</strong></div>
          <div><span>观察记录</span><strong>{snapshot.items.length}</strong></div>
          <div><span>状态边界</span><strong>只读观察</strong></div>
        </div>
      </section>
      <div className="notice">
        <strong>GPU 数据解释边界</strong>
        <p>
          Capacity 与 Allocatable 是 Kubernetes Node.status 上报值，不是当前空闲 GPU、
          物理设备健康、DRA 释放结果或可计费容量。
        </p>
      </div>
    </>
  );
}

function useResourceList(items: ObservationItem[]) {
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState("all");
  const [cluster, setCluster] = useState("");
  const [resourceName, setResourceName] = useState("");
  const resourceNames = observationFacetOptions(items.map(item => item.reported_quantity?.resource_name ?? ""), resourceName);
  const clusters = observationFacetOptions(items.map(item => item.resource.cluster_id), cluster);
  const [order, setOrder] = useState<"asc" | "desc" | "source">("asc");
  const [pageSize, setPageSize] = useState(defaultResourcePageSize);
  const [page, setPage] = useState(1);
  const now = new Date();
  const result = selectResourceRows(items.map((item) => ({
    item,
    name: item.resource.name,
    cluster: item.resource.cluster_id,
    status: deriveDisplayStatus(item, now),
    search: observationSearchFields(item),
    resourceName: item.reported_quantity?.resource_name,
    identity: observationIdentity(item),
  })), { query, status, cluster, resourceName, descending: order === "desc", sourceOrder: order === "source", page, pageSize });
  useEffect(() => {
    if (page !== result.page) setPage(result.page);
  }, [page, result.page]);
  return {
    ...result, query, status, cluster, clusters, resourceName, resourceNames, order, pageSize, sourceTotal: items.length,
    changeQuery: (value: string) => { setQuery(value); setPage(1); },
    changeStatus: (value: string) => { setStatus(value); setPage(1); },
    changeCluster: (value: string) => { setCluster(value); setPage(1); },
    changeResourceName: (value: string) => { setResourceName(value); setPage(1); },
    changeSort: (value: "asc" | "desc" | "source") => { setOrder(value); setPage(1); },
    changePageSize: (value: number) => { setPageSize(value); setPage(1); },
    reset: () => { setQuery(""); setStatus("all"); setCluster(""); setResourceName(""); setOrder("asc"); setPageSize(defaultResourcePageSize); setPage(1); },
    setPage,
  };
}

function ResourceListControls({ list, showResourceType = false }: { list: ReturnType<typeof useResourceList>; showResourceType?: boolean }) {
  return (
    <div className="resource-list-controls resource-search">
      <label>搜索资源
        <input type="search" autoComplete="off" value={list.query} onChange={(event) => list.changeQuery(event.target.value)}
          placeholder="节点、集群或资源类型" />
      </label>
      <label>观察状态
        <select value={list.status} onChange={(event) => list.changeStatus(event.target.value)}>
          <option value="all">全部状态</option>
          {Object.entries(statusLabels).map(([value, label]) => <option key={value} value={value}>状态：{label}</option>)}
        </select>
      </label>
      <label>名称排序
        <select name="sort" value={list.order} onChange={(event) => list.changeSort(event.target.value as "asc" | "desc" | "source")}>
          <option value="asc">升序</option><option value="desc">降序</option><option value="source">来源顺序</option>
        </select>
      </label>
      <label>所属集群
        <select value={list.cluster} onChange={(event) => list.changeCluster(event.target.value)}>
          <option value="">全部集群</option>
          {list.clusters.map(({ value, missing }) => <option key={value} value={value}>集群：{value}{missing ? "（当前快照未上报）" : ""}</option>)}
        </select>
      </label>
      {showResourceType && <label>资源类型筛选
        <select name="resourceName" value={list.resourceName} onChange={(event) => list.changeResourceName(event.target.value)}>
          <option value="">全部资源类型</option>
          {list.resourceNames.map(({ value, missing }) => <option key={value} value={value}>资源类型：{value}{missing ? "（当前快照未上报）" : ""}</option>)}
        </select>
      </label>}
      <label>每页条数
        <select name="pageSize" value={list.pageSize} onChange={(event) => list.changePageSize(Number(event.target.value))}>
          {resourcePageSizes.map(size => <option key={size} value={size}>{size}</option>)}
        </select>
      </label>
      <button type="button" className="secondary-button" disabled={!list.query} onClick={() => list.changeQuery("")}>清除搜索</button>
      <button type="button" className="secondary-button" onClick={list.reset}>重置筛选</button>
      <span className="record-count" aria-live="polite">匹配 {list.total} / 共 {list.sourceTotal} 条记录</span>
      <div className="resource-list-pagination">
        <span role="status">第 {list.page} / {list.pageCount} 页</span>
        <button type="button" className="secondary-button" disabled={list.page <= 1} onClick={() => list.setPage(list.page - 1)}>上一页</button>
        <button type="button" className="secondary-button" disabled={list.page >= list.pageCount} onClick={() => list.setPage(list.page + 1)}>下一页</button>
      </div>
    </div>
  );
}

function NodeEvidence({ item, items }: { item: ObservationItem; items: ObservationItem[] }) {
  const freshness = deriveFreshness(item, new Date());
  const ambiguous = hasAmbiguousNodeIdentity(item, items);
  const reports = relatedGPUReports(item, items);
  return (
    <details className="node-evidence">
      <summary>查看节点证据</summary>
      <div className="cell-subtitle">来源：{item.source || "未上报"}</div>
      <div className="cell-subtitle">来源版本：{item.source_revision || "未上报"}</div>
      <div className="cell-subtitle">诊断原因：{item.reason_code || "未上报"}</div>
      <div className="cell-subtitle">诊断消息：{item.message || "未上报"}</div>
      <div className="cell-subtitle">观察新鲜度：{freshness}</div>
      <div className="cell-subtitle">节点观察时间：{formatTime(item.observed_at)}</div>
      <div className="cell-subtitle">节点有效截止：{formatTime(item.expires_at)}</div>
      {!ambiguous && <div className="cell-subtitle">同项目、集群、来源及 Node UID 的 GPU 上报：{reports.length} 条</div>}
      {ambiguous ? <div className="cell-subtitle">Node UID 身份冲突，拒绝关联 GPU 上报。</div> : reports.length === 0 ? <div className="cell-subtitle">未取得可关联的 GPU 上报，不代表没有 GPU。</div> :
        <ul className="node-related-reports">
          {reports.map(report => {
            const evidence = deriveGPUReportEvidence(report);
            return <li key={observationIdentity(report)}>
              <div>资源类型：{report.reported_quantity?.resource_name || "未上报"}</div>
              <div>Capacity：{evidence.capacity} · Allocatable：{evidence.allocatable}</div>
              <div>数量证据：{evidence.quantity.kind} · 观察新鲜度：{deriveFreshness(report, new Date())}</div>
              <div>上报 RV：{report.resource.resource_version || "未上报"}</div>
              <div>上报来源版本：{evidence.sourceRevision}</div>
              <div>上报观察时间：{formatTime(report.observed_at)}</div>
              <div>上报有效截止：{formatTime(report.expires_at)}</div>
            </li>;
          })}
        </ul>}
      <div className="cell-subtitle">GPU 扩展资源上报不证明物理设备身份、健康或空闲容量。</div>
      <div className="cell-subtitle">主机与物理设备身份：未取得独立证据</div>
    </details>
  );
}

function Clusters({ items }: { items: ObservationItem[] }) {
  const nodes = items.filter((item) => item.resource.kind === "Node");
  const list = useResourceList(nodes);
  if (nodes.length === 0) return <EmptyState>当前授权快照没有 Node 观察记录。</EmptyState>;

  return (
    <section className="panel">
      <div className="panel-heading">
        <div>
          <h2>Clusters / Nodes</h2>
          <p>节点状态、身份和观察时效</p>
        </div>
        <span className="record-count">{nodes.length} 条记录</span>
      </div>
      <ResourceListControls list={list} />
      {list.total === 0 && <EmptyState>没有匹配的资源，请调整搜索或筛选条件。</EmptyState>}
      <div className="table-scroll" role="region" aria-label="集群与节点上报表格" tabIndex={0}>
        <table>
          <thead>
            <tr>
              <th>集群 / 节点</th>
              <th>状态</th>
              <th>Node UID</th>
              <th>resourceVersion</th>
              <th>观察时间</th>
              <th>有效截止</th>
            </tr>
          </thead>
          <tbody>
            {list.rows.map(({ item }) => (
              <tr key={observationIdentity(item)}>
                <td>
                  <strong>{item.resource.name}</strong>
                  <span className="cell-subtitle">{item.resource.cluster_id}</span>
                  <NodeEvidence key={JSON.stringify([item.resource.uid, item.source])} item={item} items={items} />
                </td>
                <td><StatusBadge item={item} /></td>
                <td className="mono">{item.resource.uid || "未上报"}</td>
                <td className="mono">{item.resource.resource_version || "未上报"}</td>
                <td>{formatTime(item.observed_at)}</td>
                <td>{formatTime(item.expires_at)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}

function GPUs({ items }: { items: ObservationItem[] }) {
  const reports = items.filter((item) => item.resource.kind === "NodeGPUResource");
  const list = useResourceList(reports);
  if (reports.length === 0) return <EmptyState>当前授权快照没有 GPU 扩展资源上报。</EmptyState>;

  return (
    <>
      <div className="notice">
        <strong>Node.status 资源上报，不是设备清单</strong>
        <p>不根据 Capacity 或 Allocatable 推导空闲数量、利用率、设备 UUID 或物理释放状态。</p>
      </div>
      <section className="panel">
        <div className="panel-heading">
          <div>
            <h2>GPU Resource Reports</h2>
            <p>按节点与扩展资源类型展示原始上报值</p>
          </div>
          <span className="record-count">{reports.length} 条记录</span>
        </div>
        <ResourceListControls list={list} showResourceType />
        {list.total === 0 && <EmptyState>没有匹配的资源，请调整搜索或筛选条件。</EmptyState>}
        <div className="table-scroll" role="region" aria-label="GPU 资源上报表格" tabIndex={0}>
          <table>
            <thead>
              <tr>
                <th>节点</th>
                <th>资源类型</th>
                <th>Capacity</th>
                <th>Allocatable</th>
                <th>数据一致性</th>
                <th>观察状态</th>
                <th>Node UID / RV</th>
              </tr>
            </thead>
            <tbody>
              {list.rows.map(({ item }) => {
                const evidence = deriveGPUReportEvidence(item);
                const { quantity, capacity, allocatable } = evidence;
                const node = relatedNodeForGPUReport(item, items);
                const freshness = deriveFreshness(item, new Date());
                return (
                  <tr key={observationIdentity(item)}>
                    <td><strong>{item.resource.name}</strong><span className="cell-subtitle">{item.resource.cluster_id}</span></td>
                    <td className="mono">{item.reported_quantity?.resource_name || "未上报"}</td>
                    <td className="numeric">{capacity}</td>
                    <td className="numeric">{allocatable}</td>
                    <td>
                      {quantity.kind === "CONFLICT"
                        ? <span className="badge badge-conflict">CONFLICT</span>
                        : quantity.kind === "UNVERIFIED"
                          ? <span className="badge badge-unknown">未验证</span>
                          : <span className="badge badge-current">数量格式有效</span>}
                    </td>
                    <td>
                      <StatusBadge item={item} />
                      <span className="cell-subtitle">
                        观察新鲜度：{freshness === "CURRENT" ? "CURRENT" : freshness}
                        · 物理设备状态：未验证
                      </span>
                    </td>
                    <td className="mono">
                      {item.resource.node_uid || "Node UID 未上报"}
                      <span className="cell-subtitle">RV {item.resource.resource_version || "未上报"}</span>
                      <details>
                        <summary>查看上报证据</summary>
                        <div className="cell-subtitle">来源：{evidence.source}</div>
                        <div className="cell-subtitle">来源版本：{evidence.sourceRevision}</div>
                        <div className="cell-subtitle">诊断原因：{evidence.reasonCode}</div>
                        <div className="cell-subtitle">诊断消息：{evidence.message}</div>
                        <div className="cell-subtitle">观察时间：{formatTime(item.observed_at)}</div>
                        <div className="cell-subtitle">有效截止：{formatTime(item.expires_at)}</div>
                        {node.kind === "MATCHED" ? (
                          <>
                            <div className="cell-subtitle">关联 Node 观察：{node.node.resource.name}</div>
                            <div className="cell-subtitle">关联 Node RV：{node.node.resource.resource_version || "未上报"}</div>
                            <div className="cell-subtitle">关联 Node 新鲜度：{deriveFreshness(node.node, new Date())}</div>
                          </>
                        ) : <div className="cell-subtitle">关联 Node 观察：{node.kind === "AMBIGUOUS" ? "身份冲突" : "未匹配"}</div>}
                        <div className="cell-subtitle">设备身份、型号、驱动、显存：未取得设备级证据</div>
                      </details>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>
    </>
  );
}

function Workloads({ mode, sessionVerified }: { mode: ConsoleMode; sessionVerified: boolean }) {
  const access = workloadAccess(mode, sessionVerified);
  const reason = access.reason === "DEMO_UNSUPPORTED"
    ? "Demo 仅包含合成基础设施观察，不提供 Workload 执行记录。"
    : access.reason === "SESSION_REQUIRED"
      ? "需要验证 Live 会话。"
      : "当前 Console 未开放 Workload 浏览器授权接口。";
  return (
    <section className="panel" aria-labelledby="workload-access-title">
      <div className="panel-heading">
        <div>
          <h2 id="workload-access-title">Workload 操作可用性</h2>
          <p>仅在服务端授权接口可用时读取或提交操作。</p>
        </div>
        <span className="badge badge-unavailable">API 不可用</span>
      </div>
      <div className="workload-access">
        <div className="notice" role="status">
          <strong>{reason}</strong>
          <p>未读取 Workload 列表，不代表零条记录。未取得生命周期、Kueue 准入、Pod 或设备释放证据。</p>
        </div>
        <div className="snapshot-facts">
          <div><span>列表与详情</span><strong>{access.list && access.detail ? "可读取" : "未读取"}</strong></div>
          <div><span>生命周期证据</span><strong>UNKNOWN</strong></div>
          <div><span>诊断代码</span><strong className="mono">{access.reason}</strong></div>
        </div>
        <div className="workload-actions">
          <button className="secondary-button" type="button" disabled={!access.create}>创建 Workload</button>
          <button className="secondary-button" type="button" disabled={!access.remove}>删除 Workload</button>
        </div>
        <p className="muted">接受请求（202 Accepted）不代表 Pod 已运行；删除请求已接受也不代表资源已经释放。</p>
      </div>
    </section>
  );
}

export function App() {
  const mode = resolveConsoleMode(document.body.dataset.mode);
  if (!mode) {
    return (
      <main className="content">
        <section className="error-panel" role="alert">
          <h2>控制台入口不可用</h2>
          <p>未确认 Demo 或 Live 入口模式，未发起数据读取。请使用服务端提供的控制台入口重新加载。</p>
          <p className="error-code">诊断代码：CONSOLE_MODE_UNVERIFIED</p>
        </section>
      </main>
    );
  }
  return <Console key={mode} mode={mode} />;
}

function Console({ mode }: { mode: ConsoleMode }) {
  const queryClient = useQueryClient();
  const [page, setPage] = useState<Page>("dashboard");
  const [theme, setTheme] = useState<ThemePreference>("system");
  const [navCollapsed, setNavCollapsed] = useState(false);
  const [signedOut, setSignedOut] = useState(false);
  const lastSessionMarker = useRef<string | null>(null);
  const [liveSuspended, setLiveSuspended] = useState(document.visibilityState === "hidden");
  const [liveEpoch, setLiveEpoch] = useState(0);
  const [referenceEpoch, setReferenceEpoch] = useState(0);

  useEffect(() => {
    if (mode !== "live") return;
    function suspend() {
      // Remove sensitive content before a browser can retain the page in BFCache.
      void queryClient.cancelQueries({ queryKey: ["observations", "live"] });
      flushSync(() => {
        setLiveSuspended(true);
        setLiveEpoch((epoch) => epoch + 1);
      });
    }
    function resume() {
      if (document.visibilityState !== "hidden") setLiveSuspended(false);
    }
    function visibilityChanged() {
      if (document.visibilityState === "hidden") suspend();
      else resume();
    }
    document.addEventListener("visibilitychange", visibilityChanged);
    window.addEventListener("pagehide", suspend);
    window.addEventListener("pageshow", resume);
    return () => {
      document.removeEventListener("visibilitychange", visibilityChanged);
      window.removeEventListener("pagehide", suspend);
      window.removeEventListener("pageshow", resume);
    };
  }, [mode, queryClient]);

  const snapshotQuery = useQuery<SnapshotEnvelope, Error>({
    queryKey: ["observations", mode, mode === "live" ? liveEpoch : 0],
    queryFn: async ({ signal }) => {
      if (mode === "demo") return { snapshot: await fetchDemoSnapshot() };
      try {
        const result = await fetchLiveSnapshot((input, options) =>
          fetch(input, {
            ...options,
            signal: options?.signal ? AbortSignal.any([signal, options.signal]) : signal,
          }));
        signal.throwIfAborted();
        if (lastSessionMarker.current !== null &&
            lastSessionMarker.current !== result.session.marker) {
          lastSessionMarker.current = null;
          setSignedOut(true);
          throw new ConsoleAPIError("SESSION_CHANGED");
        }
        lastSessionMarker.current = result.session.marker;
        return result;
      } catch (error) {
        signal.throwIfAborted();
        if (error instanceof ConsoleAPIError && error.code === "SESSION_CHANGED") {
          lastSessionMarker.current = null;
          setSignedOut(true);
        }
        throw error;
      }
    },
    enabled: mode === "demo" || (!signedOut && !liveSuspended),
    gcTime: mode === "live" ? 0 : 300_000,
    staleTime: 0,
    refetchInterval: 30_000,
    refetchOnWindowFocus: true,
    refetchIntervalInBackground: false,
    retry: false,
  });

  // Keep credential arguments out of TanStack's retained mutation variables.
  const loginBusy = useRef(false);
  const [loginPending, setLoginPending] = useState(false);
  const [loginError, setLoginError] = useState<unknown>();

  const logoutMutation = useMutation({
    mutationFn: () => logoutConsole(),
    onMutate: () => {
      // Withdraw the rendered snapshot and in-memory continuity marker before revocation.
      lastSessionMarker.current = null;
      setSignedOut(true);
      void queryClient.cancelQueries({ queryKey: ["observations", "live"] });
      setLiveEpoch((epoch) => epoch + 1);
    },
  });

  async function submitLogin(input: LoginInput) {
    if (loginBusy.current || logoutMutation.isPending) return;
    loginBusy.current = true;
    setLoginPending(true);
    setLoginError(undefined);
    logoutMutation.reset();
    setSignedOut(true);
    lastSessionMarker.current = null;
    void queryClient.cancelQueries({ queryKey: ["observations", "live"] });
    try {
      await loginConsole(input.username, input.password);
      setLiveEpoch((epoch) => epoch + 1);
      setSignedOut(false);
    } catch (error) {
      setLoginError(error);
    } finally {
      loginBusy.current = false;
      setLoginPending(false);
    }
  }

  const queryUnauthorized = snapshotQuery.isError &&
    snapshotQuery.error instanceof ConsoleAPIError &&
    snapshotQuery.error.status === 401;
  const showLogin = mode === "live" && (signedOut || queryUnauthorized);
  const loginErrorText = loginError instanceof ConsoleAPIError && loginError.status === 401
    ? "登录失败，用户名或密码不正确。"
    : logoutMutation.error
      ? "退出未能确认，当前观察数据已清除。请重新登录验证。"
      : loginError
        ? "登录未能确认，请检查服务连接后重试。"
        : undefined;

  const liveRevalidating = mode === "live" && (liveSuspended || snapshotQuery.isFetching);
  const verifiedData = mode === "live" && (signedOut || liveRevalidating || snapshotQuery.isError)
    ? undefined
    : snapshotQuery.data;
  function withdrawReferenceAuthority(error: ConsoleAPIError) {
    setReferenceEpoch((epoch) => epoch + 1);
    if (error.status === 401 || error.code === "SESSION_CHANGED" || error.code === "SESSION_UNVERIFIED" || error.code === "SESSION_FINGERPRINT_UNAVAILABLE") {
      lastSessionMarker.current = null;
      setSignedOut(true);
      void queryClient.cancelQueries({ queryKey: ["observations", "live"] });
      setLiveEpoch((epoch) => epoch + 1);
    } else {
      void snapshotQuery.refetch();
    }
  }
  const session = verifiedData?.session;
  const snapshot = verifiedData?.snapshot;
  const [clockRevision, setClockRevision] = useState(0);
  useEffect(() => {
    if (!snapshot) return;
    const delay = nextFreshnessDelay(snapshot.items, new Date());
    if (delay === undefined) return;
    const timer = window.setTimeout(
      () => setClockRevision((revision) => revision + 1),
      delay,
    );
    return () => window.clearTimeout(timer);
  }, [snapshot, clockRevision]);

  return (
    <div className={"app-shell" + (navCollapsed ? " nav-collapsed" : "")} data-theme={theme}>
      <aside className="sidebar">
        <div className="brand">
          <span className="brand-symbol">C</span>
          <div className="brand-copy"><strong>Compute Control Panel</strong><span>GPU Infrastructure</span></div>
        </div>
        <button
          type="button"
          className="sidebar-toggle"
          aria-label={navCollapsed ? "展开侧栏" : "收起侧栏"}
          aria-expanded={!navCollapsed}
          aria-controls="console-navigation"
          title={navCollapsed ? "展开侧栏" : "收起侧栏"}
          onClick={() => setNavCollapsed((collapsed) => !collapsed)}
        ><span aria-hidden="true">{navCollapsed ? "»" : "«"}</span><span className="nav-label">收起侧栏</span></button>
        <div className="sidebar-caption">WORKSPACE</div>
        <nav id="console-navigation" className="navigation" aria-label="主导航">
          <button className={page === "dashboard" ? "nav-button active" : "nav-button"} aria-label="Dashboard" aria-current={page === "dashboard" ? "page" : undefined} title="Dashboard" onClick={() => setPage("dashboard")} type="button">
            <span className="nav-icon" aria-hidden="true">◫</span><span className="nav-label">Dashboard</span>
          </button>
          <button className={page === "clusters" ? "nav-button active" : "nav-button"} aria-label="Clusters" aria-current={page === "clusters" ? "page" : undefined} title="Clusters" onClick={() => setPage("clusters")} type="button">
            <span className="nav-icon" aria-hidden="true">▦</span><span className="nav-label">Clusters</span>
          </button>
          <button className={page === "gpus" ? "nav-button active" : "nav-button"} aria-label="GPUs" aria-current={page === "gpus" ? "page" : undefined} title="GPUs" onClick={() => setPage("gpus")} type="button">
            <span className="nav-icon" aria-hidden="true">▤</span><span className="nav-label">GPUs</span>
          </button>
          <button className={page === "workloads" ? "nav-button active" : "nav-button"} aria-label="Workloads" aria-current={page === "workloads" ? "page" : undefined} title="Workloads" onClick={() => setPage("workloads")} type="button">
            <span className="nav-icon" aria-hidden="true">▧</span><span className="nav-label">Workloads</span>
          </button>
          <button className={page === "setup" ? "nav-button active" : "nav-button"} aria-label="Setup" aria-current={page === "setup" ? "page" : undefined} title="Setup" onClick={() => setPage("setup")} type="button">
            <span className="nav-icon" aria-hidden="true">⚙</span><span className="nav-label">Setup</span>
          </button>
        </nav>
        <div className="sidebar-bottom">
          <span className="read-only-mark">READ ONLY</span>
          <p>不包含集群写入或 GPU 分配操作。</p>
          <span className="build-label">CCP CONSOLE PREVIEW</span>
        </div>
      </aside>

      <div className="workspace">
        <header className="topbar">
          <div className="breadcrumb">Workspace <span>/</span> <strong>{page[0].toUpperCase() + page.slice(1)}</strong></div>
          <div className="topbar-actions">
            <span className="project-label" title={session?.project_id ?? (mode === "demo" ? "demo-project" : "未登录")}>{session?.project_id ?? (mode === "demo" ? "demo-project" : "未登录")}</span>
            <label className="theme-control">
              <span>主题</span>
              <select aria-label="界面主题" value={theme} onChange={(event) => {
                const value = event.target.value;
                if (value === "system" || value === "light" || value === "dark") setTheme(value);
              }}>
                <option value="system">系统</option>
                <option value="light">浅色</option>
                <option value="dark">深色</option>
              </select>
            </label>
            {mode === "live" && session && (
              <button className="text-button" disabled={logoutMutation.isPending} onClick={() => logoutMutation.mutate()} type="button">
                {logoutMutation.isPending ? "退出中…" : "退出登录"}
              </button>
            )}
          </div>
        </header>

        <main className="content">
          <section className={"environment-banner " + mode} role="note">
            <span className="environment-tag">{mode.toUpperCase()}</span>
            <div>
              <strong>{mode === "demo" ? "合成演示数据" : "真实 Kubernetes 只读观察"}</strong>
              <p>
                {mode === "demo"
                  ? "数据来自 synthetic/demo，不代表真实集群、设备身份或物理容量。"
                  : "数据来自当前授权项目的 Node.status；不证明物理 GPU 空闲、健康或已释放。"}
              </p>
            </div>
          </section>

          {showLogin ? (
            <LoginPanel
              pending={loginPending || logoutMutation.isPending}
              error={loginErrorText}
              onSubmit={submitLogin}
            />
          ) : (snapshotQuery.isPending || liveRevalidating) ? (
            <section className="loading-panel" role="status">正在验证数据源与观察快照…</section>
          ) : snapshotQuery.isError ? (
            <ErrorPanel error={snapshotQuery.error} onRetry={() => void snapshotQuery.refetch()} />
          ) : snapshot ? (
            <>
              <div className="page-heading">
                <div>
                  <p className="eyebrow">COMPUTE / OBSERVABILITY</p>
                  <h1>{page === "dashboard" ? "资源总览" : page === "clusters" ? "集群与节点" : page === "gpus" ? "GPU 资源上报" : page === "setup" ? "安装与接入诊断" : "Workload 管理"}</h1>
                  <p>{page === "dashboard" ? "从可信来源、项目范围和观察时间理解基础设施。" : page === "clusters" ? "查看 Kubernetes Node 状态、身份和观察有效期。" : page === "gpus" ? "查看节点上报的扩展资源数量，不推导设备可用性。" : page === "setup" ? "查看已验证的观察读取证据及未完成的部署检查。" : "查看当前 Workload 接口和操作授权边界。"}</p>
                </div>
                <button className="secondary-button" disabled={snapshotQuery.isFetching} onClick={() => { setReferenceEpoch((epoch) => epoch + 1); void snapshotQuery.refetch(); }} type="button">
                  {snapshotQuery.isFetching ? "验证中…" : "刷新观察"}
                </button>
              </div>
              <div className="status-strip" role="status">
                <span className="status-dot" aria-hidden="true" />
                <strong>{mode === "demo" ? "Demo 数据已加载" : "Live 会话与项目范围已验证"}</strong>
                <span>来源模式：{snapshot.data_mode}</span>
                <span>生成时间：{formatTime(snapshot.generated_at)}</span>
              </div>
              {page === "dashboard"
                ? <Dashboard snapshot={snapshot} onNavigate={setPage} />
                : page === "clusters"
                  ? <>
                      <Clusters items={snapshot.items} />
                      {mode === "live" && session && <HostInventoryReader key={JSON.stringify([liveEpoch, referenceEpoch, snapshotQuery.dataUpdatedAt, session.marker])} session={session} onAuthorityFailure={withdrawReferenceAuthority} />}
                    </>
                  : page === "gpus"
                    ? <>
                        <GPUs items={snapshot.items} />
                        {mode === "live" && session && <GPUReferencePanel key={JSON.stringify([liveEpoch, referenceEpoch, snapshotQuery.dataUpdatedAt, session.marker])} session={session} onAuthorityFailure={withdrawReferenceAuthority} />}
                      </>
                    : page === "setup"
                      ? <SetupDiagnostics mode={mode} snapshot={snapshot} sessionVerified={Boolean(session)} />
                      : <Workloads mode={mode} sessionVerified={Boolean(session)} />}
            </>
          ) : null}
          <footer className="footer">Compute Control Panel · Read-only infrastructure observations · Preview build</footer>
        </main>
      </div>
    </div>
  );
}
