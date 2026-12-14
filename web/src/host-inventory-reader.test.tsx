import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { HostInventoryReader } from "./HostInventoryReader";
import { ConsoleAPIError, fetchHostInventory } from "./api";

vi.mock("./api", async (original) => {
  const actual = await original<typeof import("./api")>();
  return { ...actual, fetchHostInventory: vi.fn() };
});
const read = vi.mocked(fetchHostInventory);
const session = { project_id: "project-a", marker: "a".repeat(64) };
const scope = { ...session, tenant_id: "tenant-a", pool_id: "pool-a", provider_id: "provider-a", cluster_scope: "cluster-a", cluster_uid: "uid-a", model_id: "model-a", gpu_id: "gpu-a", shape_id: "shape-a", fabric_id: "fabric-a" };
const now = new Date("2026-12-14T00:00:02Z");
const payload = {
  kind: "AUTHORIZED_HOST_LIVENESS_EVIDENCE", expires_at: "2026-12-14T00:00:04Z", physical_gpu_verified: false,
  items: [{ host_id: "host-fixture", provider_id: "provider-a", cluster_scope: "cluster-a", node_uid: "node-a", node_resource_version: "42", lease_uid: "lease-a", lease_resource_version: "43", last_recorded_at: "2026-12-14T00:00:00Z", observed_at: "2026-12-14T00:00:01Z", expires_at: "2026-12-14T00:00:05Z" }],
};
const result = { state: "SCOPED" as const, session: scope, payload };

function mount() {
  vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout", "performance"] });
  vi.setSystemTime(now);
  return render(<HostInventoryReader session={session} onAuthorityFailure={vi.fn()} />);
}
async function clickRead() {
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "读取主机资产" })); });
}
afterEach(() => {
  cleanup();
  read.mockReset();
  vi.useRealTimers();
});
it("only reads on explicit action and withdraws verified records at expiry", async () => {
  read.mockResolvedValue(result);
  mount();
  expect(read).not.toHaveBeenCalled();
  await clickRead();
  expect(screen.getByText("host-fixture")).toBeInTheDocument();
  await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
  expect(screen.queryByText("host-fixture")).not.toBeInTheDocument();
  expect(screen.queryByRole("table")).not.toBeInTheDocument();
  expect(screen.getByText("主机资产证据已撤回，请重新读取")).toBeInTheDocument();
});
it("withdraws authorized empty results too", async () => {
  read.mockResolvedValue({ ...result, payload: { ...payload, items: [] } });
  mount();
  await clickRead();
  expect(screen.getByText(/不代表不存在主机/)).toBeInTheDocument();
  await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
  expect(screen.queryByText(/不代表不存在主机/)).not.toBeInTheDocument();
});
it("withdraws on a failed refresh rather than publishing an empty count", async () => {
  read.mockResolvedValueOnce(result).mockRejectedValueOnce(new ConsoleAPIError("FORBIDDEN", 403));
  mount();
  await clickRead();
  expect(screen.getByText("host-fixture")).toBeInTheDocument();
  await clickRead();
  expect(screen.queryByText("host-fixture")).not.toBeInTheDocument();
  expect(screen.queryByText(/当前授权证据记录/)).not.toBeInTheDocument();
});
it("discards a late result after pagehide and cancels the request", async () => {
  let resolve!: (value: typeof result) => void;
  read.mockImplementation(() => new Promise(resolveValue => { resolve = resolveValue; }));
  mount();
  await clickRead();
  const signal = read.mock.calls[0][2];
  fireEvent(window, new Event("pagehide"));
  expect(signal?.aborted).toBe(true);
  await act(async () => { resolve(result); });
  expect(screen.queryByText("host-fixture")).not.toBeInTheDocument();
});
it("does not display counts when the route is disabled", async () => {
  read.mockResolvedValue({ state: "NOT_ENABLED" });
  mount();
  await clickRead();
  expect(screen.getByText("主机资产未启用")).toBeInTheDocument();
  expect(screen.queryByText(/当前授权证据记录/)).not.toBeInTheDocument();
});
