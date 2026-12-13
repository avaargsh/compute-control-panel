import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App } from "./App";

const session = { authenticated: true, project_id: "fixture-project", csrf_token: "fixture-token" };
const matched = { state: "MATCHED_REFERENCES", counts: { same_resource_plugin_references: 0, namespace_claim_references: 17 } };
function response(body: unknown, status = 200): Response {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response;
}
function mount(mode: "live" | "demo", read = () => Promise.resolve(response(matched))) {
  document.body.dataset.mode = mode;
  vi.stubGlobal("crypto", { subtle: { digest: async () => new Uint8Array(32).buffer } });
  const fetcher = vi.fn((path: string) => {
    if (path === "/api/v1/gpu-references") return read();
    if (path === "/api/v1/console/session") return Promise.resolve(response(session));
    return Promise.resolve(response({ data_mode: mode, generated_at: "2026-12-01T00:00:00Z", items: [] }));
  });
  vi.stubGlobal("fetch", fetcher);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><App /></QueryClientProvider>);
  return fetcher;
}
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  document.body.removeAttribute("data-mode");
});
const reads = (fetcher: ReturnType<typeof mount>) => fetcher.mock.calls.filter(([path]) => path === "/api/v1/gpu-references").length;
async function openLive() {
  await screen.findByText("Live 会话与项目范围已验证");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  return screen.getByRole("region", { name: "本机 GPU 引用摘要（可选）" });
}
it("never offers or reads Live references in Demo", async () => {
  const fetcher = mount("demo");
  await screen.findByText("Demo 数据已加载");
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  expect(screen.queryByRole("button", { name: "读取 GPU 引用" })).not.toBeInTheDocument();
  expect(reads(fetcher)).toBe(0);
});
it("reads explicitly even when the Node snapshot is empty and labels references rather than devices", async () => {
  const fetcher = mount("live");
  const panel = await openLive();
  expect(reads(fetcher)).toBe(0);
  fireEvent.click(within(panel).getByRole("button", { name: "读取 GPU 引用" }));
  await within(panel).findByText("引用已匹配");
  expect(within(panel).getByText("同资源插件引用：0")).toBeInTheDocument();
  expect(within(panel).getByText("命名空间 Claim 引用：17")).toBeInTheDocument();
  expect(reads(fetcher)).toBe(1);
});
it("distinguishes disabled and unknown without rendering reference counters", async () => {
  let next = response({}, 404);
  mount("live", () => Promise.resolve(next));
  const panel = await openLive();
  const button = within(panel).getByRole("button", { name: "读取 GPU 引用" });
  fireEvent.click(button);
  await within(panel).findByText("未启用或入口不可用");
  next = response({ state: "UNKNOWN" });
  fireEvent.click(button);
  await within(panel).findByText("证据未知");
  expect(within(panel).queryByText(/同资源插件引用：/)).not.toBeInTheDocument();
});
it("withdraws an already rendered result when leaving the GPU page or refreshing", async () => {
  const fetcher = mount("live");
  let panel = await openLive();
  fireEvent.click(within(panel).getByRole("button", { name: "读取 GPU 引用" }));
  await within(panel).findByText("命名空间 Claim 引用：17");
  fireEvent.click(screen.getByRole("button", { name: /Clusters/ }));
  expect(screen.queryByText("命名空间 Claim 引用：17")).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: /GPUs/ }));
  panel = screen.getByRole("region", { name: "本机 GPU 引用摘要（可选）" });
  expect(within(panel).queryByText("命名空间 Claim 引用：17")).not.toBeInTheDocument();
  fireEvent.click(within(panel).getByRole("button", { name: "读取 GPU 引用" }));
  await within(panel).findByText("命名空间 Claim 引用：17");
  fireEvent.click(screen.getByRole("button", { name: "刷新观察" }));
  await waitFor(() => expect(screen.queryByText("命名空间 Claim 引用：17")).not.toBeInTheDocument());
  await screen.findByText("Live 会话与项目范围已验证");
  expect(reads(fetcher)).toBe(2);
});
it("does not publish a late positive result after pagehide", async () => {
  let finish!: (value: Response) => void;
  const fetcher = mount("live", () => new Promise<Response>(resolve => { finish = resolve; }));
  const panel = await openLive();
  fireEvent.click(within(panel).getByRole("button", { name: "读取 GPU 引用" }));
  await waitFor(() => expect(reads(fetcher)).toBe(1));
  fireEvent(window, new Event("pagehide"));
  expect(screen.queryByRole("region", { name: "本机 GPU 引用摘要（可选）" })).not.toBeInTheDocument();
  await act(async () => { finish(response(matched)); });
  expect(screen.queryByText("命名空间 Claim 引用：17")).not.toBeInTheDocument();
});
it("withdraws reference values on authorization denial and never displays zero as fallback", async () => {
  let next = response(matched);
  mount("live", () => Promise.resolve(next));
  const panel = await openLive();
  fireEvent.click(within(panel).getByRole("button", { name: "读取 GPU 引用" }));
  await within(panel).findByText("命名空间 Claim 引用：17");
  next = response({}, 403);
  fireEvent.click(within(panel).getByRole("button", { name: "读取 GPU 引用" }));
  await waitFor(() => expect(screen.queryByText("命名空间 Claim 引用：17")).not.toBeInTheDocument());
  expect(screen.queryByText("同资源插件引用：0")).not.toBeInTheDocument();
});
