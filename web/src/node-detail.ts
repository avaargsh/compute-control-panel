import type { ObservationItem } from "./observation";

// Bind resource reports to the observed Kubernetes Node identity, never its
// display name alone. Resource versions are separate evidence, not identities.
function matchesNodeReport(node: ObservationItem, report: ObservationItem): boolean {
  const uid = node.resource.uid;
  return node.resource.kind === "Node" && !!uid && !!node.source &&
    report.resource.kind === "NodeGPUResource" &&
    report.project_id === node.project_id &&
    report.resource.cluster_id === node.resource.cluster_id &&
    (report.resource.namespace ?? "") === (node.resource.namespace ?? "") &&
    report.source === node.source && report.resource.node_uid === uid;
}

export function relatedGPUReports(node: ObservationItem, items: readonly ObservationItem[]): ObservationItem[] {
  return items.filter(item => matchesNodeReport(node, item));
}

export type RelatedNodeEvidence = { kind: "UNMATCHED" | "AMBIGUOUS" } |
  { kind: "MATCHED"; node: ObservationItem };

// Reverse association is display-only and confined to the same authorized
// snapshot. Never choose an arbitrary Node when multiple names claim one UID.
export function relatedNodeForGPUReport(report: ObservationItem, items: readonly ObservationItem[]): RelatedNodeEvidence {
  const nodes = items.filter(node => matchesNodeReport(node, report));
  if (nodes.length === 1) return { kind: "MATCHED", node: nodes[0] };
  return { kind: nodes.length === 0 ? "UNMATCHED" : "AMBIGUOUS" };
}
