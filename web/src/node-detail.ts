import type { ObservationItem } from "./observation";

// Bind resource reports to the observed Kubernetes Node identity, never its
// display name alone. Resource versions are separate evidence, not identities.
export function relatedGPUReports(node: ObservationItem, items: readonly ObservationItem[]): ObservationItem[] {
  const uid = node.resource.uid;
  if (node.resource.kind !== "Node" || !uid || !node.source) return [];
  return items.filter(item =>
    item.resource.kind === "NodeGPUResource" &&
    item.project_id === node.project_id &&
    item.resource.cluster_id === node.resource.cluster_id &&
    (item.resource.namespace ?? "") === (node.resource.namespace ?? "") &&
    item.source === node.source &&
    item.resource.node_uid === uid);
}
