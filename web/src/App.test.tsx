import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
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
  return render(
    <QueryClientProvider client={client}>
      <App />
    </QueryClientProvider>,
  );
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
    expect(await screen.findByText("nvidia.com/gpu")).toBeInTheDocument();
    expect(screen.getAllByText("0")).toHaveLength(2);
    expect(screen.getByText("未验证")).toBeInTheDocument();
    expect(screen.queryByText(/空闲 GPU 数量/)).not.toBeInTheDocument();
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
