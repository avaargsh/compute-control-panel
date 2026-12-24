type SetupItem = { resource: { kind: string; cluster_id: string } };
type SetupState = "DEMO_ONLY" | "SESSION_REQUIRED" | "NO_NODE_OBSERVATIONS" | "NODE_OBSERVATIONS_READ";
interface SetupDiagnostics {
  state: SetupState;
  nodeCount: number | null;
  clusterCount: number | null;
}

// A successful observation read is not an install, registration or RBAC audit.
export function deriveSetupDiagnostics(mode: "demo" | "live", sessionVerified: boolean, items: readonly SetupItem[]): SetupDiagnostics {
  if (mode === "demo" || !sessionVerified) {
    return { state: mode === "demo" ? "DEMO_ONLY" : "SESSION_REQUIRED", nodeCount: null, clusterCount: null };
  }
  const nodes = items.filter(item => item.resource.kind === "Node");
  return {
    state: nodes.length ? "NODE_OBSERVATIONS_READ" : "NO_NODE_OBSERVATIONS",
    nodeCount: nodes.length,
    clusterCount: new Set(nodes.map(item => item.resource.cluster_id)).size,
  };
}
