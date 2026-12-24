import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App } from "./App";

function response(body: unknown, status = 200): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  } as Response;
}

const demoSnapshot = {
  data_mode: "demo",
  generated_at: "2026-12-04T00:00:00.000Z",
  items: [
    {
      project_id: "demo-project",
      resource: {
        cluster_id: "demo-cluster",
        kind: "Node",
        name: "demo-worker-01",
        uid: "demo-node-uid",
        resource_version: "10",
      },
      status: "AVAILABLE",
      source: "synthetic/demo",
      observed_at: "2026-12-03T23:59:00.000Z",
      expires_at: "2030-01-01T00:00:00.000Z",
    },
    {
      project_id: "demo-project",
      resource: {
        cluster_id: "demo-cluster",
        kind: "NodeGPUResource",
        name: "demo-worker-01",
        node_uid: "demo-node-uid",
        resource_version: "10",
      },
      reported_quantity: {
        resource_name: "nvidia.com/gpu",
        capacity: "0",
        allocatable: "0",
      },
      status: "UNKNOWN",
      source: "synthetic/demo",
      observed_at: "2026-12-03T23:59:00.000Z",
      expires_at: "2030-01-01T00:00:00.000Z",
    },
  ],
};

function renderConsole(mode: "demo" | "live") {
  document.body.dataset.mode = mode;
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchInterval: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <App />
    </QueryClientProvider>,
  );
  return client;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  document.body.removeAttribute("data-mode");
});

describe("React Console experience", () => {
  it("shows the permanent Demo provenance and shared three-page navigation", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response(demoSnapshot)));
    renderConsole("demo");

    expect(await screen.findByText("合成演示数据")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Dashboard/ })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Clusters/ })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /GPUs/ })).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
    expect(await screen.findByRole("cell", { name: "nvidia.com/gpu" })).toBeInTheDocument();
    expect(screen.getAllByText("0")).toHaveLength(2);
    expect(within(screen.getByRole("table")).getByText("未验证")).toBeInTheDocument();
    expect(screen.queryByText(/空闲 GPU 数量/)).not.toBeInTheDocument();
  });

  it("switches theme and collapses navigation without changing observation authority", async () => {
    const fetcher = vi.fn().mockResolvedValue(response(demoSnapshot));
    vi.stubGlobal("fetch", fetcher);
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    const shell = screen.getByRole("navigation", { name: "主导航" }).closest(".app-shell");
    expect(shell).toHaveAttribute("data-theme", "system");
    const theme = screen.getByRole("combobox", { name: "界面主题" });
    fireEvent.change(theme, { target: { value: "dark" } });
    expect(shell).toHaveAttribute("data-theme", "dark");
    fireEvent.change(theme, { target: { value: "light" } });
    expect(shell).toHaveAttribute("data-theme", "light");
    fireEvent.change(theme, { target: { value: "system" } });
    expect(shell).toHaveAttribute("data-theme", "system");
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);
    const collapse = screen.getByRole("button", { name: "收起侧栏" });
    expect(collapse).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(collapse);
    expect(shell).toHaveClass("nav-collapsed");
    expect(screen.getByRole("button", { name: "展开侧栏" })).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(screen.getByRole("button", { name: "GPUs" }));
    expect(screen.getByRole("button", { name: "GPUs" })).toHaveAttribute("aria-current", "page");
    expect(screen.queryByRole("button", { name: "Dashboard" })).not.toHaveAttribute("aria-current");
    expect(screen.getByRole("region", { name: "GPU 资源上报表格" })).toHaveAttribute("tabindex", "0");
    expect(await screen.findByRole("cell", { name: "nvidia.com/gpu" })).toBeInTheDocument();
    expect(fetcher.mock.calls.every(([path]) => path === "/api/v1/observations")).toBe(true);
  });

  it("reports a failed connection and waits for a verified retry instead of presenting stale data as healthy", async () => {
    const fetcher = vi.fn().mockRejectedValue(new TypeError("connection failed"));
    vi.stubGlobal("fetch", fetcher);
    renderConsole("demo");
    expect(await screen.findByText("诊断代码：TRANSPORT_FAILED")).toBeInTheDocument();
    expect(screen.getByText(/连接断开、超时或暂时不可达/)).toBeInTheDocument();
    expect(screen.queryByText("Demo 数据已加载")).not.toBeInTheDocument();
    fetcher.mockResolvedValue(response(demoSnapshot));
    fireEvent.click(screen.getByRole("button", { name: "重新验证" }));
    expect(await screen.findByText("Demo 数据已加载")).toBeInTheDocument();
  });

  it("requires a Live administrator session before showing resource pages", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ error: "authentication required" }, 401)));
    renderConsole("live");

    expect(await screen.findByRole("heading", { name: "管理员登录" })).toBeInTheDocument();
    expect(screen.getByLabelText("用户名")).toBeInTheDocument();
    expect(screen.getByLabelText("密码")).toBeInTheDocument();
    expect(screen.queryByText("demo-worker-01")).not.toBeInTheDocument();
  });
});

const liveSession = { authenticated: true, project_id: "private-project", csrf_token: "fixture-token" };
const liveSnapshot = {
  ...demoSnapshot,
  data_mode: "live",
  items: demoSnapshot.items.map((item) => ({
    ...item,
    project_id: liveSession.project_id,
    source: "kubernetes/core/v1/node.status",
    resource: { ...item.resource, name: "private-worker" },
  })),
};

function stubLive() {
  vi.stubGlobal("crypto", { subtle: { digest: async () => new Uint8Array(32).buffer } });
  const fetcher = vi.fn().mockImplementation((path: string) =>
    Promise.resolve(response(path.endsWith("/session") ? liveSession : liveSnapshot)));
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

describe("Live snapshot withdrawal", () => {
  it("withdraws previous records and project identity while revalidating and after a 403", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.getByText("private-worker")).toBeInTheDocument();

    let finish!: (value: Response) => void;
    fetcher.mockImplementationOnce(() => new Promise<Response>((resolve) => { finish = resolve; }));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("正在验证数据源与观察快照…");
    expect(screen.queryByText("private-worker")).not.toBeInTheDocument();
    expect(screen.queryByText("private-project")).not.toBeInTheDocument();
    finish(response({}, 403));
    await screen.findByText("诊断代码：FORBIDDEN");
    expect(screen.queryByText("private-project")).not.toBeInTheDocument();
  });

  it("isolates a malformed resource identity during refresh instead of rendering it", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.getByText("private-worker")).toBeInTheDocument();

    const malformed = {
      ...liveSnapshot,
      items: [{
        ...liveSnapshot.items[0],
        resource: { ...liveSnapshot.items[0].resource, uid: { invalid: "uid" } },
      }],
    };
    fetcher.mockImplementation((path: string) =>
      Promise.resolve(response(path.endsWith("/session") ? liveSession : malformed)));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("诊断代码：OBSERVATION_INVALID");
    expect(screen.queryByText("private-worker")).not.toBeInTheDocument();
    expect(screen.queryByText("private-project")).not.toBeInTheDocument();
  });

  it("withdraws private data on pagehide and revalidates on pageshow", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.getByText("private-worker")).toBeInTheDocument();
    fireEvent(window, new Event("pagehide"));
    expect(screen.queryByText("private-worker")).not.toBeInTheDocument();
    expect(screen.queryByText("private-project")).not.toBeInTheDocument();
    fetcher.mockResolvedValue(response({}, 401));
    fireEvent(window, new Event("pageshow"));
    await screen.findByRole("heading", { name: "管理员登录" });
    expect(screen.queryByText("private-worker")).not.toBeInTheDocument();
  });
});


it("does not retain login credentials in TanStack mutation state", async () => {
  const fetcher = stubLive();
  fetcher.mockResolvedValueOnce(response({}, 401));
  const client = renderConsole("live");
  await screen.findByRole("heading", { name: "管理员登录" });
  let finish!: (value: Response) => void;
  fetcher.mockImplementationOnce(() => new Promise<Response>((resolve) => { finish = resolve; }));
  fireEvent.change(screen.getByLabelText("用户名"), { target: { value: "fixture-admin" } });
  fireEvent.change(screen.getByLabelText("密码"), { target: { value: "fixture-password" } });
  fireEvent.click(screen.getByRole("button", { name: "登录并读取授权资源" }));
  await screen.findByRole("button", { name: "正在验证…" });
  expect(screen.getByLabelText("密码")).toHaveValue("");
  expect(client.getMutationCache().getAll().every((mutation) => mutation.state.variables === undefined)).toBe(true);
  finish(response({ authenticated: true }));
  await screen.findByText("Live 会话与项目范围已验证");
});

it("marks expired observations stale without waiting for a network refresh", async () => {
  const now = Date.now();
  const expiring = {
    ...demoSnapshot,
    items: [{
      ...demoSnapshot.items[0],
      observed_at: new Date(now - 1000).toISOString(),
      expires_at: new Date(now + 1500).toISOString(),
    }],
  };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response(expiring)));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
  expect(await within(screen.getByRole("table")).findByText("来源报告正常")).toBeInTheDocument();
  expect(await within(screen.getByRole("table")).findByText("观察过期", {}, { timeout: 3000 })).toBeInTheDocument();
});

it("shows an individual zero and expandable GPU report evidence without claiming physical devices", async () => {
  const gpu = {
    ...demoSnapshot.items[1],
    reported_quantity: { resource_name: "nvidia.com/gpu", capacity: "0", allocatable: "" },
    source_revision: "42",
    reason_code: "NODE_ALLOCATABLE_NOT_FREE_CAPACITY",
  };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [gpu] })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  expect(await screen.findByText("0")).toBeInTheDocument();
  expect(screen.getByText("未上报或无效")).toBeInTheDocument();
  expect(screen.getByText("查看上报证据").closest("details")).not.toBeNull();
  expect(screen.getByText("来源版本：42")).toBeInTheDocument();
  expect(screen.getByText("诊断原因：NODE_ALLOCATABLE_NOT_FREE_CAPACITY")).toBeInTheDocument();
  expect(screen.getByText("设备身份、型号、驱动、显存：未取得设备级证据")).toBeInTheDocument();
});

it("withdraws expanded Live GPU evidence during refresh, denial and recovery", async () => {
  const fetcher = stubLive();
  const oldGPU = { ...liveSnapshot.items[1], source_revision: "old-private-revision", message: "old-private-evidence" };
  const current = { ...liveSnapshot, items: [oldGPU] };
  fetcher.mockImplementation((path: string) => Promise.resolve(response(path.endsWith("/session") ? liveSession : current)));
  renderConsole("live");
  await screen.findByText("Live 会话与项目范围已验证");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  const summary = await screen.findByText("查看上报证据");
  const details = summary.closest("details")!;
  details.open = true;
  expect(screen.getByText("诊断消息：old-private-evidence")).toBeInTheDocument();

  let finish!: (value: Response) => void;
  fetcher.mockImplementationOnce(() => new Promise<Response>((resolve) => { finish = resolve; }));
  fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
  await screen.findByText("正在验证数据源与观察快照…");
  expect(screen.queryByText("诊断消息：old-private-evidence")).not.toBeInTheDocument();
  expect(screen.queryByText("查看上报证据")).not.toBeInTheDocument();
  finish(response({}, 403));
  await screen.findByText("诊断代码：FORBIDDEN");
  expect(screen.queryByText("来源版本：old-private-revision")).not.toBeInTheDocument();

  const updated = { ...current, items: [{ ...oldGPU, source_revision: "new-private-revision", message: "new-private-evidence" }] };
  fetcher.mockImplementation((path: string) => Promise.resolve(response(path.endsWith("/session") ? liveSession : updated)));
  fireEvent.click(screen.getByRole("button", { name: "重新验证" }));
  await screen.findByText("来源版本：new-private-revision");
  expect(screen.queryByText("诊断消息：old-private-evidence")).not.toBeInTheDocument();
  expect(screen.getByText("查看上报证据").closest("details")!.open).toBe(false);
});

it("marks an expanded GPU report stale at expiry without claiming device health", async () => {
  const now = Date.now();
  const gpu = { ...demoSnapshot.items[1], observed_at: new Date(now - 1000).toISOString(), expires_at: new Date(now + 1500).toISOString() };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [gpu] })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  const details = (await screen.findByText("查看上报证据")).closest("details")!;
  details.open = true;
  expect(screen.getByText(/观察新鲜度：CURRENT/)).toBeInTheDocument();
  await within(screen.getByRole("table")).findByText("观察过期", {}, { timeout: 3000 });
  expect(screen.getByText(/观察新鲜度：STALE/)).toBeInTheDocument();
  expect(details.open).toBe(true);
  expect(screen.getByText("设备身份、型号、驱动、显存：未取得设备级证据")).toBeInTheDocument();
});

it("does not present Demo observations as Workload records or send unsupported requests", async () => {
  const fetcher = vi.fn().mockResolvedValue(response(demoSnapshot));
  vi.stubGlobal("fetch", fetcher);
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /Workloads/ }));
  expect(screen.getByRole("heading", { name: "Workload 管理" })).toBeInTheDocument();
  expect(screen.getByText("DEMO_UNSUPPORTED")).toBeInTheDocument();
  expect(screen.getByText(/未读取 Workload 列表，不代表零条记录/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "创建 Workload" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "删除 Workload" })).toBeDisabled();
  expect(screen.queryByRole("table")).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "创建 Workload" }));
  expect(fetcher.mock.calls.every(([path]) => path === "/api/v1/observations")).toBe(true);
});

it("does not infer Workload permission from the verified Live observation session", async () => {
  const fetcher = stubLive();
  renderConsole("live");
  await screen.findByText("Live 会话与项目范围已验证");
  fireEvent.click(screen.getByRole("button", { name: /Workloads/ }));
  expect(screen.getByText("API_UNAVAILABLE")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "创建 Workload" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "删除 Workload" })).toBeDisabled();
  expect(screen.queryByText("DEMO_UNSUPPORTED")).not.toBeInTheDocument();
  expect(fetcher.mock.calls.every(([path]) => path === "/api/v1/observations" || path === "/api/v1/console/session")).toBe(true);
  fetcher.mockResolvedValue(response({}, 403));
  fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
  await screen.findByText("诊断代码：FORBIDDEN");
  expect(screen.queryByText("API_UNAVAILABLE")).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "创建 Workload" })).not.toBeInTheDocument();
});

it.each([undefined, "", "preview", "LIVE"])("does not mount the console or read data for invalid entry mode %s", (mode) => {
  if (mode === undefined) document.body.removeAttribute("data-mode");
  else document.body.dataset.mode = mode;
  const fetcher = vi.fn();
  vi.stubGlobal("fetch", fetcher);
  render(<App />);
  expect(screen.getByRole("alert")).toHaveTextContent("CONSOLE_MODE_UNVERIFIED");
  expect(screen.queryByRole("navigation")).not.toBeInTheDocument();
  expect(fetcher).not.toHaveBeenCalled();
});

it("shows impossible GPU observation timestamps as unverified instead of normalizing them", async () => {
  const gpu = { ...demoSnapshot.items[1], observed_at: "2026-02-30T00:00:00Z" };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [gpu] })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  expect(screen.getByText(/观察新鲜度：UNKNOWN/)).toBeInTheDocument();
  expect(screen.getByText("观察时间：时间未验证")).toBeInTheDocument();
});


describe("resource text search", () => {
  it("filters nodes by name or cluster, distinguishes no match and resets", async () => {
    const otherNode = {
      ...demoSnapshot.items[0],
      resource: { ...demoSnapshot.items[0].resource, cluster_id: "west-cluster", name: "west-worker", uid: "west-uid" },
    };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [...demoSnapshot.items, otherNode] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.getByText("demo-worker-01")).toBeInTheDocument();
    expect(screen.getByText("west-worker")).toBeInTheDocument();
    const search = screen.getByLabelText("搜索资源");
    fireEvent.change(search, { target: { value: " WEST-CLUSTER " } });
    expect(screen.getByText("west-worker")).toBeInTheDocument();
    expect(screen.queryByText("demo-worker-01")).not.toBeInTheDocument();
    expect(screen.getByText("匹配 1 / 共 2 条记录")).toBeInTheDocument();
    fireEvent.change(search, { target: { value: "DEMO-WORKER" } });
    expect(screen.getByText("demo-worker-01")).toBeInTheDocument();
    expect(screen.queryByText("west-worker")).not.toBeInTheDocument();
    fireEvent.change(search, { target: { value: "does-not-exist" } });
    expect(screen.getByText("没有匹配的资源，请调整搜索或筛选条件。")).toBeInTheDocument();
    expect(screen.getByText("匹配 0 / 共 2 条记录")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "清除搜索" }));
    expect(search).toHaveValue("");
    expect(screen.getByText("demo-worker-01")).toBeInTheDocument();
    expect(screen.getByText("west-worker")).toBeInTheDocument();
  });

  it("searches GPU resource types without changing explicit zero or evidence", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response(demoSnapshot)));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
    const search = screen.getByLabelText("搜索资源");
    fireEvent.change(search, { target: { value: " NVIDIA.COM/GPU " } });
    expect(screen.getByRole("cell", { name: "nvidia.com/gpu" })).toBeInTheDocument();
    expect(screen.getAllByText("0")).toHaveLength(2);
    expect(screen.getByText("查看上报证据")).toBeInTheDocument();
    fireEvent.change(search, { target: { value: "missing" } });
    expect(screen.queryByRole("cell", { name: "nvidia.com/gpu" })).not.toBeInTheDocument();
    expect(screen.getByRole("option", { name: "资源类型：nvidia.com/gpu" })).toBeInTheDocument();
    expect(screen.queryByText("查看上报证据")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "清除搜索" }));
    expect(screen.getByRole("cell", { name: "nvidia.com/gpu" })).toBeInTheDocument();
  });

  it("distinguishes a genuinely empty snapshot from a search miss", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.getByText("当前授权快照没有 Node 观察记录。")).toBeInTheDocument();
    expect(screen.queryByText("没有匹配的资源，请调整搜索或筛选条件。")).not.toBeInTheDocument();
  });

  it("withdraws Live search terms and rows on denied refresh and resets on recovery", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: "private-worker" } });
    expect(screen.getByText("private-worker")).toBeInTheDocument();
    fetcher.mockResolvedValueOnce(response({}, 403));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("诊断代码：FORBIDDEN");
    expect(screen.queryByLabelText("搜索资源")).not.toBeInTheDocument();
    expect(screen.queryByText("private-worker")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重新验证" }));
    await screen.findByText("private-worker");
    expect(screen.getByLabelText("搜索资源")).toHaveValue("");
  });
});


it("searches, filters and pages the authorized node snapshot", async () => {
  const nodes = Array.from({ length: 21 }, (_, i) => ({
    ...demoSnapshot.items[0],
    resource: { ...demoSnapshot.items[0].resource, name: "worker-" + String(i).padStart(2, "0") },
  }));
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: nodes })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
  expect(screen.getByText("worker-00")).toBeInTheDocument();
  expect(screen.queryByText("worker-20")).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "下一页" }));
  expect(screen.getByText("worker-20")).toBeInTheDocument();
  fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: "WORKER-00" } });
  expect(screen.getByText("worker-00")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "下一页" })).toBeDisabled();
  fireEvent.change(screen.getByLabelText("观察状态"), { target: { value: "UNAVAILABLE" } });
  expect(screen.getByText("没有匹配的资源，请调整搜索或筛选条件。")).toBeInTheDocument();
  expect(screen.queryByText("worker-00")).not.toBeInTheDocument();
});

it("searches GPU resource names without hiding evidence boundaries", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response(demoSnapshot)));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: "amd" } });
  expect(screen.queryByRole("cell", { name: "nvidia.com/gpu" })).not.toBeInTheDocument();
  fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: "NVIDIA" } });
  expect(screen.getByRole("cell", { name: "nvidia.com/gpu" })).toBeInTheDocument();
  expect(screen.getByText("Node.status 资源上报，不是设备清单")).toBeInTheDocument();
});


it("distinguishes selectable status labels from the actual observation badge", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response(demoSnapshot)));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  expect(screen.getByRole("option", { name: "状态：未验证" })).toBeInTheDocument();
  expect(within(screen.getByRole("table")).getByText("未验证")).toBeInTheDocument();
  expect(screen.getByRole("option", { name: "状态：观察过期" })).toBeInTheDocument();
  expect(screen.queryByText("观察过期")).not.toBeInTheDocument();
});

it("withdraws private search terms and results when Live observations are denied", async () => {
  const fetcher = stubLive();
  renderConsole("live");
  await screen.findByText("Live 会话与项目范围已验证");
  fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
  fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: "private-worker" } });
  expect(screen.getByText("private-worker")).toBeInTheDocument();
  let finish!: (value: Response) => void;
  fetcher.mockImplementationOnce(() => new Promise<Response>((resolve) => { finish = resolve; }));
  fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
  await screen.findByText("正在验证数据源与观察快照…");
  expect(screen.queryByLabelText("搜索资源")).not.toBeInTheDocument();
  expect(screen.queryByText("private-worker")).not.toBeInTheDocument();
  finish(response({}, 403));
  await screen.findByText("诊断代码：FORBIDDEN");
  expect(screen.queryByLabelText("搜索资源")).not.toBeInTheDocument();
  expect(screen.queryByText("private-worker")).not.toBeInTheDocument();
});


it("resets search, status, sort and page together without changing the snapshot", async () => {
  const nodes = Array.from({ length: 21 }, (_, i) => ({
    ...demoSnapshot.items[0],
    resource: { ...demoSnapshot.items[0].resource, name: "reset-worker-" + String(i).padStart(2, "0") },
  }));
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: nodes })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
  const search = screen.getByLabelText("搜索资源");
  expect(search).toHaveAttribute("autocomplete", "off");
  fireEvent.change(screen.getByLabelText("名称排序"), { target: { value: "desc" } });
  fireEvent.click(screen.getByRole("button", { name: "下一页" }));
  expect(screen.getByText("reset-worker-00")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
  expect(screen.getByText("reset-worker-00")).toBeInTheDocument();
  expect(screen.queryByText("reset-worker-20")).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "上一页" })).toBeDisabled();
  fireEvent.change(search, { target: { value: "missing" } });
  fireEvent.change(screen.getByLabelText("观察状态"), { target: { value: "UNAVAILABLE" } });
  expect(screen.getByText("没有匹配的资源，请调整搜索或筛选条件。")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
  expect(search).toHaveValue("");
  expect(screen.getByLabelText("观察状态")).toHaveValue("all");
  expect(screen.getByLabelText("名称排序")).toHaveValue("asc");
  expect(screen.getByText("reset-worker-00")).toBeInTheDocument();
});

it("preserves Node and owning Node UID search in the shared resource controls", async () => {
  const node = { ...demoSnapshot.items[0], resource: { ...demoSnapshot.items[0].resource, uid: "NODE-ID-A" } };
  const gpu = { ...demoSnapshot.items[1], resource: { ...demoSnapshot.items[1].resource, node_uid: "NODE-ID-B" } };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [node, gpu] })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
  fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: " node-id-a " } });
  expect(screen.getByText(node.resource.name)).toBeInTheDocument();
  fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: "undefined" } });
  expect(screen.queryByText(node.resource.name)).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: " NODE-ID-B " } });
  expect(screen.getByRole("cell", { name: "nvidia.com/gpu" })).toBeInTheDocument();
  expect(screen.getAllByText("0")).toHaveLength(2);
});

describe("resource search integration coverage", () => {
  it("filters GPU reports by reported resource name without changing evidence semantics", async () => {
    const first = demoSnapshot.items[1];
    const second = { ...first, resource: { ...first.resource, name: "demo-worker-02", node_uid: "demo-node-uid-02" }, reported_quantity: { ...first.reported_quantity, resource_name: "amd.com/gpu" } };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [first, second] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
    expect(screen.getByRole("cell", { name: "nvidia.com/gpu" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "amd.com/gpu" })).toBeInTheDocument();
    const search = screen.getByRole("searchbox", { name: "搜索资源" });
    fireEvent.change(search, { target: { value: "AMD.COM" } });
    expect(screen.queryByRole("cell", { name: "nvidia.com/gpu" })).not.toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "amd.com/gpu" })).toBeInTheDocument();
    expect(screen.getAllByText("0")).toHaveLength(2);
    fireEvent.change(search, { target: { value: "no-match" } });
    expect(screen.getByText("没有匹配的资源，请调整搜索或筛选条件。")).toBeInTheDocument();
    expect(screen.queryByRole("cell", { name: "amd.com/gpu" })).not.toBeInTheDocument();
  });

});

describe("exact cluster filtering", () => {
  it("filters authorized Node clusters before pagination and resets independently", async () => {
    const nodes = Array.from({ length: 21 }, (_, i) => ({
      ...demoSnapshot.items[0],
      resource: { ...demoSnapshot.items[0].resource, name: "cluster-worker-" + String(i).padStart(2, "0"), cluster_id: i < 20 ? "east" : "east-2" },
    }));
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: nodes })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    fireEvent.click(screen.getByRole("button", { name: "下一页" }));
    const cluster = screen.getByLabelText("所属集群");
    expect(screen.getAllByRole("option").filter(option => option.textContent?.startsWith("集群："))).toHaveLength(2);
    fireEvent.change(cluster, { target: { value: "east" } });
    expect(screen.getByText("cluster-worker-00")).toBeInTheDocument();
    expect(screen.queryByText("cluster-worker-20")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "上一页" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "下一页" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: "missing" } });
    expect(screen.getByText("没有匹配的资源，请调整搜索或筛选条件。")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "清除搜索" }));
    expect(cluster).toHaveValue("east");
    fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
    expect(cluster).toHaveValue("");
    expect(screen.getByRole("button", { name: "下一页" })).not.toBeDisabled();
  });

  it("filters GPU reports by exact cluster and preserves zero and evidence", async () => {
    const first = demoSnapshot.items[1];
    const second = { ...first, resource: { ...first.resource, cluster_id: "all", name: "other-gpu-node" }, reported_quantity: { ...first.reported_quantity, resource_name: "amd.com/gpu" } };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [first, second] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
    fireEvent.change(screen.getByLabelText("所属集群"), { target: { value: "all" } });
    expect(screen.getByRole("cell", { name: "amd.com/gpu" })).toBeInTheDocument();
    expect(screen.queryByRole("cell", { name: "nvidia.com/gpu" })).not.toBeInTheDocument();
    expect(screen.getAllByText("0")).toHaveLength(2);
    expect(screen.getByText("查看上报证据")).toBeInTheDocument();
  });

  it("withdraws private cluster options on Live denial and resets on recovery", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    fireEvent.change(screen.getByLabelText("所属集群"), { target: { value: "demo-cluster" } });
    expect(screen.getByRole("option", { name: "集群：demo-cluster" })).toBeInTheDocument();
    fetcher.mockResolvedValueOnce(response({}, 403));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("诊断代码：FORBIDDEN");
    expect(screen.queryByLabelText("所属集群")).not.toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "集群：demo-cluster" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重新验证" }));
    await screen.findByText("private-worker");
    expect(screen.getByLabelText("所属集群")).toHaveValue("");
  });
});


describe("exact GPU resource type convergence", () => {
  it("intersects exact resource type with cluster and query and resets without changing zero evidence", async () => {
    const first = demoSnapshot.items[1];
    const second = { ...first, resource: { ...first.resource, name: "shared-worker" }, reported_quantity: { ...first.reported_quantity, resource_name: "nvidia.com/gpu-shared" } };
    const third = { ...first, resource: { ...first.resource, cluster_id: "west", name: "west-worker" } };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [first, second, third] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
    fireEvent.change(screen.getByLabelText("资源类型筛选"), { target: { value: "nvidia.com/gpu" } });
    expect(screen.queryByText("shared-worker")).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("所属集群"), { target: { value: "demo-cluster" } });
    fireEvent.change(screen.getByLabelText("搜索资源"), { target: { value: "NVIDIA" } });
    expect(screen.queryByText("west-worker")).not.toBeInTheDocument();
    expect(screen.getAllByText("0")).toHaveLength(2);
    expect(screen.getByText("查看上报证据")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
    expect(screen.getByLabelText("资源类型筛选")).toHaveValue("");
    expect(screen.getByText("shared-worker")).toBeInTheDocument();
    expect(screen.getByText("west-worker")).toBeInTheDocument();
  });

  it("withdraws resource facet options and private rows on Live denial and resets on recovery", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
    fireEvent.change(screen.getByLabelText("资源类型筛选"), { target: { value: "nvidia.com/gpu" } });
    expect(screen.getByText("private-worker")).toBeInTheDocument();
    fetcher.mockResolvedValueOnce(response({}, 403));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("诊断代码：FORBIDDEN");
    expect(screen.queryByLabelText("资源类型筛选")).not.toBeInTheDocument();
    expect(screen.queryByText("private-worker")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重新验证" }));
    await screen.findByText("private-worker");
    expect(screen.getByLabelText("资源类型筛选")).toHaveValue("");
  });

  it("intersects exact cluster and freshness-aware display status and resets", async () => {
    const stale = { ...demoSnapshot.items[0], resource: { ...demoSnapshot.items[0].resource, cluster_id: "west", name: "stale-worker" }, observed_at: new Date(Date.now() - 60000).toISOString(), expires_at: new Date(Date.now() - 1000).toISOString() };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [...demoSnapshot.items, stale] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    fireEvent.change(screen.getByLabelText("所属集群"), { target: { value: "west" } });
    fireEvent.change(screen.getByLabelText("观察状态"), { target: { value: "STALE" } });
    expect(screen.getByText("stale-worker")).toBeInTheDocument();
    expect(screen.queryByText("demo-worker-01")).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("观察状态"), { target: { value: "AVAILABLE" } });
    expect(screen.queryByText("stale-worker")).not.toBeInTheDocument();
    expect(screen.getByText("匹配 0 / 共 2 条记录")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
    expect(screen.getByText("stale-worker")).toBeInTheDocument();
    expect(screen.getByText("demo-worker-01")).toBeInTheDocument();
  });
});

describe("Setup diagnostics", () => {
  it("does not turn Demo observations into a verified cluster connection", async () => {
    const fetcher = vi.fn().mockResolvedValue(response(demoSnapshot));
    vi.stubGlobal("fetch", fetcher);
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Setup/ }));
    expect(screen.getByRole("heading", { name: "安装与接入诊断" })).toBeInTheDocument();
    expect(screen.getByText("DEMO_ONLY")).toBeInTheDocument();
    expect(screen.getByText("不代表集群已接入")).toBeInTheDocument();
    expect(screen.getByText("ccp-console -check-config", { selector: "code" })).toBeInTheDocument();
    expect(screen.getByText("-check-node-source", { selector: "code" })).toBeInTheDocument();
    expect(screen.getByText(/任一预检非零退出时停止启动/)).toBeInTheDocument();
    expect(fetcher.mock.calls.every(([path]) => path === "/api/v1/observations")).toBe(true);
  });

  it("withdraws Setup facts while Live refresh is pending and denied", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /Setup/ }));
    expect(screen.getByText("NODE_OBSERVATIONS_READ")).toBeInTheDocument();
    expect(screen.getByText("安装状态与 RBAC 完整权限未验证")).toBeInTheDocument();
    let finish!: (value: Response) => void;
    fetcher.mockImplementationOnce(() => new Promise<Response>((resolve) => { finish = resolve; }));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("正在验证数据源与观察快照…");
    expect(screen.queryByText("NODE_OBSERVATIONS_READ")).not.toBeInTheDocument();
    finish(response({}, 403));
    await screen.findByText("诊断代码：FORBIDDEN");
    expect(screen.queryByText("NODE_OBSERVATIONS_READ")).not.toBeInTheDocument();
    expect(fetcher.mock.calls.every(([path]) => path === "/api/v1/observations" || path === "/api/v1/console/session")).toBe(true);
  });
});


describe("Dashboard resource navigation", () => {
  it("opens the corresponding authorized resource list from Dashboard without changing reported quantities", async () => {
    const fetcher = vi.fn().mockResolvedValue(response(demoSnapshot));
    vi.stubGlobal("fetch", fetcher);
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");

    fireEvent.click(screen.getByRole("button", { name: "查看集群" }));
    expect(screen.getByRole("heading", { name: "集群与节点" })).toBeInTheDocument();
    expect(screen.getByText("demo-worker-01")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Dashboard/ }));

    fireEvent.click(screen.getByRole("button", { name: "查看节点" }));
    expect(screen.getByRole("heading", { name: "集群与节点" })).toBeInTheDocument();
    expect(screen.getByText("demo-node-uid")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Dashboard/ }));

    fireEvent.click(screen.getByRole("button", { name: "查看 GPU 资源上报" }));
    expect(screen.getByRole("heading", { name: "GPU 资源上报" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "nvidia.com/gpu" })).toBeInTheDocument();
    expect(screen.getAllByText("0")).toHaveLength(2);
    expect(screen.getByText("Node.status 资源上报，不是设备清单")).toBeInTheDocument();
    expect(fetcher.mock.calls.every(([path]) => path === "/api/v1/observations")).toBe(true);
  });

  it("withdraws Dashboard shortcuts when Live verification fails and never reveals Demo data", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    expect(screen.getByRole("button", { name: "查看节点" })).toBeInTheDocument();

    let finish!: (value: Response) => void;
    fetcher.mockImplementationOnce(() => new Promise<Response>((resolve) => { finish = resolve; }));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("正在验证数据源与观察快照…");
    expect(screen.queryByRole("button", { name: "查看节点" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "查看 GPU 资源上报" })).not.toBeInTheDocument();
    finish(response({}, 403));
    await screen.findByText("诊断代码：FORBIDDEN");
    expect(screen.queryByRole("button", { name: "查看节点" })).not.toBeInTheDocument();
    expect(screen.queryByText("demo-worker-01")).not.toBeInTheDocument();
    expect(screen.queryByText("private-project")).not.toBeInTheDocument();
  });
});


describe("canonical list convergence", () => {
  it("preserves the default 20-row view and supports configurable paging and source order", async () => {
    const nodes = Array.from({ length: 27 }, (_, i) => {
      const name = "converge-node-" + String(i + 1).padStart(2, "0");
      return { ...demoSnapshot.items[0], resource: { ...demoSnapshot.items[0].resource, name, uid: "uid-" + name } };
    }).reverse();
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: nodes })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.getByLabelText("每页条数")).toHaveValue("20");
    fireEvent.change(screen.getByLabelText("每页条数"), { target: { value: "10" } });
    expect(screen.getByText("第 1 / 3 页")).toBeInTheDocument();
    expect(screen.getByText("converge-node-01")).toBeInTheDocument();
    expect(screen.queryByText("converge-node-11")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "下一页" }));
    expect(screen.getByText("converge-node-11")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("名称排序"), { target: { value: "source" } });
    expect(screen.getByText("第 1 / 3 页")).toBeInTheDocument();
    expect(screen.getByText("converge-node-27")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
    expect(screen.getByLabelText("每页条数")).toHaveValue("20");
    expect(screen.getByLabelText("名称排序")).toHaveValue("asc");
  });

  it("keeps a missing selected cluster explicit after a Demo refresh", async () => {
    const other = { ...demoSnapshot.items[0], resource: { ...demoSnapshot.items[0].resource, name: "other-node", cluster_id: "other-cluster", uid: "other-uid" } };
    const fetcher = vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [demoSnapshot.items[0], other] }));
    vi.stubGlobal("fetch", fetcher);
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    fireEvent.change(screen.getByLabelText("所属集群"), { target: { value: "other-cluster" } });
    expect(screen.getByText("other-node")).toBeInTheDocument();
    fetcher.mockResolvedValue(response(demoSnapshot));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByRole("option", { name: "集群：other-cluster（当前快照未上报）" });
    expect(screen.getByLabelText("所属集群")).toHaveValue("other-cluster");
    expect(screen.queryByText("demo-worker-01")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
    expect(screen.getByText("demo-worker-01")).toBeInTheDocument();
  });
});

describe("read-only Node evidence", () => {
  it("shows current Node evidence and only UID-bound reports, including explicit zero", async () => {
    const unrelated = { ...demoSnapshot.items[1], resource: { ...demoSnapshot.items[1].resource, name: "other-report", node_uid: "recreated-uid" } };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [...demoSnapshot.items, unrelated] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    const details = screen.getByText("查看节点证据").closest("details")!;
    details.open = true;
    const evidence = within(details);
    expect(evidence.getByText("来源：synthetic/demo")).toBeInTheDocument();
    expect(evidence.getByText("同项目、集群、来源及 Node UID 的 GPU 上报：1 条")).toBeInTheDocument();
    expect(evidence.getByText("Capacity：0 · Allocatable：0")).toBeInTheDocument();
    expect(evidence.getByText("GPU 扩展资源上报不证明物理设备身份、健康或空闲容量。")).toBeInTheDocument();
  });
  it("does not infer zero devices when Node UID is absent", async () => {
    const node = { ...demoSnapshot.items[0], resource: { ...demoSnapshot.items[0].resource, uid: undefined } };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [node, demoSnapshot.items[1]] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.getByText("未取得可关联的 GPU 上报，不代表没有 GPU。")).toBeInTheDocument();
  });
  it("withdraws expanded Node evidence on Live denial and does not restore expanded details", async () => {
    const fetcher = stubLive();
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    const details = screen.getByText("查看节点证据").closest("details")!;
    details.open = true;
    expect(within(details).getByText("来源：kubernetes/core/v1/node.status")).toBeInTheDocument();
    let finish!: (value: Response) => void;
    fetcher.mockImplementationOnce(() => new Promise<Response>(resolve => { finish = resolve; }));
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("正在验证数据源与观察快照…");
    expect(screen.queryByText("查看节点证据")).not.toBeInTheDocument();
    expect(screen.queryByText("来源：kubernetes/core/v1/node.status")).not.toBeInTheDocument();
    finish(response({}, 403));
    await screen.findByText("诊断代码：FORBIDDEN");
    fireEvent.click(screen.getByRole("button", { name: "重新验证" }));
    await screen.findByText("private-worker");
    expect(screen.getByText("查看节点证据").closest("details")!.open).toBe(false);
  });
});

describe("converged resource table", () => {
  it("resets to page one for a new page size without discarding the current sort", async () => {
    const nodes = Array.from({ length: 27 }, (_, i) => ({
      ...demoSnapshot.items[0],
      resource: { ...demoSnapshot.items[0].resource, name: "paging-worker-" + String(i + 1).padStart(2, "0") },
    }));
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: nodes })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    fireEvent.change(screen.getByLabelText("名称排序"), { target: { value: "desc" } });
    fireEvent.click(screen.getByRole("button", { name: "下一页" }));
    expect(screen.queryByText("paging-worker-27")).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("每页条数"), { target: { value: "10" } });
    expect(screen.getByText("第 1 / 3 页")).toBeInTheDocument();
    expect(screen.getByText("paging-worker-27")).toBeInTheDocument();
    expect(screen.queryByText("paging-worker-17")).not.toBeInTheDocument();
  });

  it("shows a disappeared cluster as selected after a successful Demo refresh", async () => {
    const node = demoSnapshot.items[0];
    const west = { ...node, resource: { ...node.resource, cluster_id: "west", name: "west-retired-worker" } };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(response({ ...demoSnapshot, items: [node, west] }))
      .mockResolvedValue(response({ ...demoSnapshot, items: [node] })));
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    fireEvent.change(screen.getByLabelText("所属集群"), { target: { value: "west" } });
    expect(screen.getByText("west-retired-worker")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    const missing = await screen.findByRole("option", { name: "集群：west（当前快照未上报）" });
    expect(missing).toHaveProperty("selected", true);
    expect(screen.queryByText("demo-worker-01")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
    expect(screen.getByText("demo-worker-01")).toBeInTheDocument();
  });
});

describe("Host Inventory live page", () => {
  const endpoint = "/api/v1/console/host-inventory";
  const scope = {
    tenant_id: "tenant-fixture", project_id: liveSession.project_id, pool_id: "pool-fixture",
    provider_id: "provider-fixture", cluster_scope: "cluster-fixture", cluster_uid: "cluster-uid-fixture",
    model_id: "model-fixture", gpu_id: "gpu-fixture", shape_id: "shape-fixture", fabric_id: "fabric-fixture",
  };
  function evidence(expired = false) {
    const now = Date.now();
    const stamp = (delta: number) => new Date(now + delta).toISOString();
    const expiry = stamp(expired ? -1000 : 60000);
    return {
      kind: "AUTHORIZED_HOST_LIVENESS_EVIDENCE", physical_gpu_verified: false,
      expires_at: expiry,
      items: [{
        host_id: "host-private-fixture", provider_id: scope.provider_id, cluster_scope: scope.cluster_scope,
        node_uid: "node-private-fixture", node_resource_version: "42", lease_uid: "lease-private-fixture",
        lease_resource_version: "43", last_recorded_at: stamp(-3000), observed_at: stamp(-2000), expires_at: expiry,
      }],
    };
  }
  function hostFetcher(options: { enabled?: boolean; expired?: boolean } = {}) {
    vi.stubGlobal("crypto", { subtle: { digest: async () => new Uint8Array(32).buffer } });
    const session = options.enabled === false ? liveSession : { ...liveSession, host_inventory_scope: scope };
    const fetcher = vi.fn(async (path: string, _init?: RequestInit) => {
      if (path === "/api/v1/console/session") return response(session);
      if (path === "/api/v1/observations") return response(liveSnapshot);
      if (path === endpoint) return response(evidence(options.expired));
      throw new Error("Unexpected endpoint: " + path);
    });
    vi.stubGlobal("fetch", fetcher);
    return fetcher;
  }
  async function openHosts() {
    renderConsole("live");
    await screen.findByText("Live 会话与项目范围已验证");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    return screen.getByRole("button", { name: "读取主机资产" });
  }

  it("never offers a Host Inventory read from Demo", async () => {
    const fetcher = vi.fn().mockResolvedValue(response(demoSnapshot));
    vi.stubGlobal("fetch", fetcher);
    renderConsole("demo");
    await screen.findByText("Demo 数据已加载");
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.queryByRole("button", { name: "读取主机资产" })).not.toBeInTheDocument();
    expect(fetcher.mock.calls.some(([path]) => path === endpoint)).toBe(false);
  });

  it("reads scoped evidence only after an explicit live action, then withdraws on navigation", async () => {
    const fetcher = hostFetcher();
    const read = await openHosts();
    expect(fetcher.mock.calls.some(([path]) => path === endpoint)).toBe(false);
    fireEvent.click(read);
    expect(await screen.findByText("host-private-fixture")).toBeInTheDocument();
    expect(screen.getByText("node-private-fixture")).toBeInTheDocument();
    expect(screen.getByText("lease-private-fixture")).toBeInTheDocument();
    expect(fetcher.mock.calls.filter(([path]) => path === endpoint)).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: /Dashboard/ }));
    expect(screen.queryByText("host-private-fixture")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
    expect(screen.queryByText("host-private-fixture")).not.toBeInTheDocument();
    expect(fetcher.mock.calls.filter(([path]) => path === endpoint)).toHaveLength(1);
  });

  it("does not request the evidence endpoint when trusted session scope is absent", async () => {
    const fetcher = hostFetcher({ enabled: false });
    fireEvent.click(await openHosts());
    await screen.findByText("主机资产未启用");
    expect(fetcher.mock.calls.some(([path]) => path === endpoint)).toBe(false);
    expect(screen.queryByText("host-private-fixture")).not.toBeInTheDocument();
  });

  it("never displays expired evidence returned by the authorized endpoint", async () => {
    hostFetcher({ expired: true });
    fireEvent.click(await openHosts());
    await screen.findByText("诊断代码：HOST_INVENTORY_INVALID");
    expect(screen.queryByText("host-private-fixture")).not.toBeInTheDocument();
    expect(screen.queryByText("lease-private-fixture")).not.toBeInTheDocument();
  });

  it("withdraws existing host identities on observation refresh", async () => {
    hostFetcher();
    fireEvent.click(await openHosts());
    await screen.findByText("host-private-fixture");
    fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
    await screen.findByText("Live 会话与项目范围已验证");
    expect(screen.queryByText("host-private-fixture")).not.toBeInTheDocument();
    expect(screen.queryByText("lease-private-fixture")).not.toBeInTheDocument();
  });

  it("aborts a pending host read on pagehide and never publishes a late result", async () => {
    const fetcher = hostFetcher();
    const read = await openHosts();
    let finish!: (value: Response) => void;
    let signal: AbortSignal | null | undefined;
    const normal = fetcher.getMockImplementation()!;
    fetcher.mockImplementation((path: string, init?: RequestInit) => {
      if (path !== endpoint) return normal(path, init);
      signal = init?.signal;
      return new Promise<Response>((resolve) => { finish = resolve; });
    });
    fireEvent.click(read);
    await waitFor(() => expect(finish).toBeTypeOf("function"));
    fireEvent(window, new Event("pagehide"));
    expect(signal?.aborted).toBe(true);
    await act(async () => { finish(response(evidence())); });
    expect(screen.queryByText("host-private-fixture")).not.toBeInTheDocument();
    expect(screen.queryByText("lease-private-fixture")).not.toBeInTheDocument();
  });

  it("rejects duplicate clicks while an authorized host read is pending", async () => {
    const fetcher = hostFetcher();
    const read = await openHosts();
    const normal = fetcher.getMockImplementation()!;
    let finish!: (value: Response) => void;
    fetcher.mockImplementation((path: string, init?: RequestInit) => {
      if (path !== endpoint) return normal(path, init);
      return new Promise<Response>(resolve => { finish = resolve; });
    });
    fireEvent.click(read);
    await waitFor(() => expect(finish).toBeTypeOf("function"));
    expect(read).toBeDisabled();
    fireEvent.click(read);
    expect(fetcher.mock.calls.filter(([path]) => path === endpoint)).toHaveLength(1);
    await act(async () => { finish(response(evidence())); });
    await screen.findByText("host-private-fixture");
    expect(read).toBeEnabled();
  });

  it("withdraws a displayed host before logout completes", async () => {
    const fetcher = hostFetcher();
    fireEvent.click(await openHosts());
    await screen.findByText("host-private-fixture");
    const normal = fetcher.getMockImplementation()!;
    let finish!: (value: Response) => void;
    fetcher.mockImplementation((path: string, init?: RequestInit) => {
      if (path !== "/api/v1/console/logout") return normal(path, init);
      return new Promise<Response>(resolve => { finish = resolve; });
    });
    fireEvent.click(screen.getByRole("button", { name: "退出登录" }));
    await screen.findByRole("heading", { name: "管理员登录" });
    expect(screen.queryByText("host-private-fixture")).not.toBeInTheDocument();
    expect(screen.queryByText("lease-private-fixture")).not.toBeInTheDocument();
    await waitFor(() => expect(finish).toBeTypeOf("function"));
    await act(async () => { finish(response({}, 204)); });
    expect(screen.queryByRole("button", { name: "读取主机资产" })).not.toBeInTheDocument();
  });

  it("cancels an in-flight host read on logout and suppresses a late response", async () => {
    const fetcher = hostFetcher();
    const read = await openHosts();
    const normal = fetcher.getMockImplementation()!;
    let finish!: (value: Response) => void;
    let signal: AbortSignal | null | undefined;
    fetcher.mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/api/v1/console/logout") return Promise.resolve(response({}, 204));
      if (path !== endpoint) return normal(path, init);
      signal = init?.signal;
      return new Promise<Response>(resolve => { finish = resolve; });
    });
    fireEvent.click(read);
    await waitFor(() => expect(finish).toBeTypeOf("function"));
    fireEvent.click(screen.getByRole("button", { name: "退出登录" }));
    await screen.findByRole("heading", { name: "管理员登录" });
    expect(signal?.aborted).toBe(true);
    await act(async () => { finish(response(evidence())); });
    expect(screen.queryByText("host-private-fixture")).not.toBeInTheDocument();
    expect(screen.queryByText("lease-private-fixture")).not.toBeInTheDocument();
  });
});

it("shows related Node evidence without equating Node and GPU report revisions", async () => {
  const node = { ...demoSnapshot.items[0], resource: { ...demoSnapshot.items[0].resource, name: "associated-worker", resource_version: "11" } };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [node, demoSnapshot.items[1]] })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  expect(await screen.findByText("关联 Node 观察：associated-worker")).toBeInTheDocument();
  expect(screen.getByText("关联 Node RV：11")).toBeInTheDocument();
  expect(screen.getByText("设备身份、型号、驱动、显存：未取得设备级证据")).toBeInTheDocument();
});

it("refuses ambiguous Node UID matches in GPU report evidence", async () => {
  const node = demoSnapshot.items[0];
  const other = { ...node, resource: { ...node.resource, name: "conflicting-worker" } };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [node, other, demoSnapshot.items[1]] })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  expect(await screen.findByText("关联 Node 观察：身份冲突")).toBeInTheDocument();
  expect(screen.queryByText(/关联 Node RV：/)).not.toBeInTheDocument();
  expect(screen.queryByText("关联 Node 观察：conflicting-worker")).not.toBeInTheDocument();
});

it("suppresses forward GPU evidence for both conflicting Nodes", async () => {
  const node = demoSnapshot.items[0];
  const other = { ...node, resource: { ...node.resource, name: "conflicting-worker" } };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ ...demoSnapshot, items: [node, other, demoSnapshot.items[1]] })));
  renderConsole("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
  expect(screen.getAllByText("Node UID 身份冲突，拒绝关联 GPU 上报。")).toHaveLength(2);
  expect(screen.queryByText(/同项目、集群、来源及 Node UID 的 GPU 上报/)).not.toBeInTheDocument();
  expect(screen.queryByText("Capacity：0 · Allocatable：0")).not.toBeInTheDocument();
});
