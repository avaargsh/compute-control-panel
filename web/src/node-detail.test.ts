import { describe, expect, it } from "vitest";
import { relatedGPUReports } from "./node-detail";
import type { ObservationItem } from "./observation";

const node: ObservationItem = Object.freeze({
  project_id: "p", source: "kubernetes/core/v1/node.status", status: "AVAILABLE",
  observed_at: "2026-12-14T00:00:00Z", expires_at: "2026-12-14T00:01:00Z",
  resource: Object.freeze({ kind: "Node", name: "worker", cluster_id: "c", uid: "uid-1", resource_version: "10" }),
});
const gpu: ObservationItem = Object.freeze({
  ...node, status: "UNKNOWN",
  resource: Object.freeze({ kind: "NodeGPUResource", name: "worker/nvidia.com/gpu", cluster_id: "c", node_uid: "uid-1", resource_version: "10" }),
  reported_quantity: Object.freeze({ resource_name: "nvidia.com/gpu", capacity: "0", allocatable: "0" }),
});
const withResource = (item: ObservationItem, patch: Partial<ObservationItem["resource"]>): ObservationItem =>
  ({ ...item, resource: { ...item.resource, ...patch } });

describe("Node report identity", () => {
  it("matches live compound names by UID and scope and preserves counters", () => {
    const result = relatedGPUReports(node, [node, gpu]);
    expect(result).toEqual([gpu]);
    expect(result[0]).toBe(gpu);
    expect(result[0].reported_quantity?.capacity).toBe("0");
  });
  it("rejects different project, cluster, namespace and source", () => {
    expect(relatedGPUReports(node, [{ ...gpu, project_id: "other" }, withResource(gpu, { cluster_id: "other" }), withResource(gpu, { namespace: "other" }), { ...gpu, source: "synthetic/demo" }])).toEqual([]);
  });
  it("rejects missing or recreated Node UID", () => {
    expect(relatedGPUReports(node, [withResource(gpu, { node_uid: undefined }), withResource(gpu, { node_uid: "recreated" })])).toEqual([]);
    expect(relatedGPUReports(withResource(node, { uid: "" }), [gpu])).toEqual([]);
  });
  it("preserves separate revisions and report identities", () => {
    const other = withResource(gpu, { name: "worker/huawei.com/Ascend910", resource_version: "11" });
    expect(relatedGPUReports(node, Object.freeze([other, gpu]))).toEqual([other, gpu]);
  });
  it("requires Node kind and a nonempty source", () => {
    expect(relatedGPUReports(gpu, [gpu])).toEqual([]);
    expect(relatedGPUReports({ ...node, source: "" }, [{ ...gpu, source: "" }])).toEqual([]);
  });
});
