import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import { HostInventoryPanel } from "./HostInventoryPanel";

const session = { tenant_id: "tenant-a", project_id: "project-a", pool_id: "pool-a", provider_id: "provider-fixture", cluster_scope: "cluster-fixture", cluster_uid: "cluster-uid-fixture", model_id: "model-fixture", gpu_id: "gpu-fixture", shape_id: "shape-fixture", fabric_id: "fabric-fixture", marker: "fixture-marker" };
const now = "2026-12-14T00:00:02Z";
const host = {
  host_id: "host-fixture", provider_id: "provider-fixture", cluster_scope: "cluster-fixture", node_uid: "node-fixture",
  node_resource_version: "42", lease_uid: "lease-fixture", lease_resource_version: "43",
  last_recorded_at: "2026-12-14T00:00:00Z", observed_at: "2026-12-14T00:00:01Z", expires_at: "2026-12-14T00:00:05Z",
};
const payload = { kind: "AUTHORIZED_HOST_LIVENESS_EVIDENCE", items: [host], expires_at: "2026-12-14T00:00:04Z", physical_gpu_verified: false };
const props = { session, evidence: { session, payload }, now };

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it("renders only authorized identity and evidence with no network request", () => {
  const fetcher = vi.fn();
  vi.stubGlobal("fetch", fetcher);
  render(<HostInventoryPanel {...props} />);
  const panel = screen.getByRole("region", { name: "主机资产证据" });
  expect(within(panel).getByRole("table")).toBeInTheDocument();
  expect(within(panel).getByText("host-fixture")).toBeInTheDocument();
  expect(within(panel).getByText("node-fixture")).toBeInTheDocument();
  expect(within(panel).getByText("lease-fixture")).toBeInTheDocument();
  expect(within(panel).getByText(/不代表物理 GPU/)).toBeInTheDocument();
  expect(fetcher).not.toHaveBeenCalled();
});

it("withdraws the table and all identities on session mismatch or missing evidence", () => {
  const { rerender } = render(<HostInventoryPanel {...props} />);
  rerender(<HostInventoryPanel {...props} session={{ ...session, marker: "new-marker" }} />);
  expect(screen.queryByText("host-fixture")).not.toBeInTheDocument();
  expect(screen.queryByText("lease-fixture")).not.toBeInTheDocument();
  expect(screen.queryByRole("table")).not.toBeInTheDocument();
  rerender(<HostInventoryPanel {...props} />);
  rerender(<HostInventoryPanel {...props} evidence={undefined} />);
  expect(screen.queryByText("node-fixture")).not.toBeInTheDocument();
});

it("withdraws positive and empty results at exact expiry", () => {
  const { rerender } = render(<HostInventoryPanel {...props} />);
  rerender(<HostInventoryPanel {...props} now={payload.expires_at} />);
  expect(screen.queryByText("host-fixture")).not.toBeInTheDocument();
  expect(screen.getByText("主机资产证据未验证或已失效")).toBeInTheDocument();
  const empty = { ...props, evidence: { session, payload: { ...payload, items: [] } } };
  rerender(<HostInventoryPanel {...empty} />);
  expect(screen.getByText(/不代表不存在主机/)).toBeInTheDocument();
  rerender(<HostInventoryPanel {...empty} now={payload.expires_at} />);
  expect(screen.queryByText(/不代表不存在主机/)).not.toBeInTheDocument();
});

it("withdraws all host details when the current full request binding changes", () => {
  const { rerender } = render(<HostInventoryPanel {...props} />);
  for (const field of ["provider_id", "pool_id", "cluster_uid", "model_id", "gpu_id", "shape_id", "fabric_id"] as const) {
    rerender(<HostInventoryPanel {...props} />);
    rerender(<HostInventoryPanel {...props} session={{ ...session, [field]: "other" }} />);
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(screen.queryByText("host-fixture")).not.toBeInTheDocument();
  }
});

it("withdraws authorized empty evidence on physical cluster or accelerator scope change", () => {
  const empty = { ...props, evidence: { session, payload: { ...payload, items: [] } } };
  const { rerender } = render(<HostInventoryPanel {...empty} />);
  for (const field of ["cluster_uid", "model_id", "gpu_id", "shape_id", "fabric_id"] as const) {
    rerender(<HostInventoryPanel {...empty} />);
    expect(screen.getByText(/不代表不存在主机/)).toBeInTheDocument();
    rerender(<HostInventoryPanel {...empty} session={{ ...session, [field]: "other" }} />);
    expect(screen.queryByText(/不代表不存在主机/)).not.toBeInTheDocument();
    expect(screen.getByText("主机资产证据未验证或已失效")).toBeInTheDocument();
  }
});
