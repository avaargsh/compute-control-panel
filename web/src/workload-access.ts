export type WorkloadAccessReason = "DEMO_UNSUPPORTED" | "SESSION_REQUIRED" | "API_UNAVAILABLE";

// The current Console router mounts only observations and session operations.
// A verified observation session does not establish Workload authorization.
export function workloadAccess(mode: "demo" | "live", sessionVerified: boolean) {
  const reason: WorkloadAccessReason = mode === "demo" ? "DEMO_UNSUPPORTED"
    : !sessionVerified ? "SESSION_REQUIRED" : "API_UNAVAILABLE";
  return { reason, list: false, detail: false, create: false, remove: false } as const;
}
