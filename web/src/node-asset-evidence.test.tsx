import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App } from "./App";

function response(body: unknown, status = 200): Response {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response;
}

const session = { authenticated: true, project_id: "fixture-project", csrf_token: "fixture-token" };
const node = {
  project_id: session.project_id,
  resource: { cluster_id: "fixture-cluster", kind: "Node", name: "fixture-node", uid: "fixture-node-uid", resource_version: "42" },
  status: "AVAILABLE",
  source: "kubernetes/core/v1/node.status",
  source_revision: "fixture-revision",
  reason_code: "FIXTURE_OBSERVED",
  message: "fixture-node-evidence",
  observed_at: "2026-12-01T00:00:00Z",
  expires_at: "2030-01-01T00:00:00Z",
};

function mountLive(items = [node]) {
  document.body.dataset.mode = "live";
  vi.stubGlobal("crypto", { subtle: { digest: async () => new Uint8Array(32).buffer } });
  const fetcher = vi.fn().mockImplementation((path: string) => Promise.resolve(
    response(path.endsWith("/session") ? session : {
      data_mode: "live", generated_at: node.observed_at, items,
    }),
  ));
  vi.stubGlobal("fetch", fetcher);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchInterval: false } } });
  render(<QueryClientProvider client={client}><App /></QueryClientProvider>);
  return fetcher;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  document.body.removeAttribute("data-mode");
});

async function openNodeEvidence() {
  await screen.findByText("Live 会话与项目范围已验证");
  fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
  const row = screen.getByText("fixture-node").closest("tr")!;
  const details = within(row).getByText("查看节点证据").closest("details")!;
  expect(details).not.toBeNull();
  details.open = true;
  return within(row);
}

it("shows source, revision and diagnostic evidence for the authorized Node without inferring host or device identity", async () => {
  mountLive();
  const row = await openNodeEvidence();
  expect(row.getByText("fixture-node-uid")).toBeInTheDocument();
  expect(row.getByText("来源：kubernetes/core/v1/node.status")).toBeInTheDocument();
  expect(row.getByText("来源版本：fixture-revision")).toBeInTheDocument();
  expect(row.getByText("诊断原因：FIXTURE_OBSERVED")).toBeInTheDocument();
  expect(row.getByText("诊断消息：fixture-node-evidence")).toBeInTheDocument();
  expect(row.getByText("主机与物理设备身份：未取得独立证据")).toBeInTheDocument();
});

it("withdraws expanded private Node evidence during Live revalidation and after authorization denial", async () => {
  const fetcher = mountLive();
  await openNodeEvidence();
  expect(screen.getByText("诊断消息：fixture-node-evidence")).toBeInTheDocument();
  let finish!: (value: Response) => void;
  fetcher.mockImplementationOnce(() => new Promise<Response>((resolve) => { finish = resolve; }));
  fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
  await screen.findByText("正在验证数据源与观察快照…");
  expect(screen.queryByText("fixture-node-uid")).not.toBeInTheDocument();
  expect(screen.queryByText("诊断消息：fixture-node-evidence")).not.toBeInTheDocument();
  finish(response({}, 403));
  await screen.findByText("诊断代码：FORBIDDEN");
  expect(screen.queryByText("查看节点证据")).not.toBeInTheDocument();
  expect(screen.queryByText("诊断消息：fixture-node-evidence")).not.toBeInTheDocument();
});
