import type { ObservationItem } from "./observation";

function sameScope(a: ObservationItem, b: ObservationItem): boolean {
  return a.project_id === b.project_id &&
    a.resource.cluster_id === b.resource.cluster_id &&
    (a.resource.namespace ?? "") === (b.resource.namespace ?? "") &&
    a.source === b.source;
}

// Bind resource reports to the observed Kubernetes Node identity, never its
// display name alone. Resource versions are separate evidence, not identities.
function matchesNodeReport(node: ObservationItem, report: ObservationItem): boolean {
  const uid = node.resource.uid;
  return node.resource.kind === "Node" && !!uid && !!node.source &&
    report.resource.kind === "NodeGPUResource" &&
    sameScope(node, report) && report.resource.node_uid === uid;
}

// The selected Node is itself an identity claim, even if the caller provides
// only report rows. A second scoped claim must suppress forward evidence too.
export function hasAmbiguousNodeIdentity(node: ObservationItem, items: readonly ObservationItem[]): boolean {
  if (node.resource.kind !== "Node" || !node.resource.uid || !node.source) return false;
  const nodes = items.filter(item => item.resource.kind === "Node" &&
    item.resource.uid === node.resource.uid && sameScope(node, item));
  return nodes.length > 1 || (nodes.length === 1 && nodes[0] !== node);
}

export function relatedGPUReports(node: ObservationItem, items: readonly ObservationItem[]): ObservationItem[] {
  if (hasAmbiguousNodeIdentity(node, items)) return [];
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
