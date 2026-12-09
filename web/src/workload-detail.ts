// Projection of internal/httpapi/workload_read.go, not a scheduler or an
// authorization mechanism. Call only with an independently authorized response.
const workloadPhases = ["REQUESTED", "ACCEPTED", "PROVISIONING", "ALLOCATED", "RELEASING", "RELEASED", "REJECTED", "FAILED_CONFIRMED"] as const;
const allocationPhases = ["PENDING", "BOUND", "RELEASING", "RELEASED", "REJECTED", "FAILED_CONFIRMED"] as const;
const operationStatuses = ["PENDING", "LEASED", "IN_FLIGHT", "UNKNOWN", "RECONCILING", "SUCCEEDED", "FAILED", "MANUAL_REVIEW", "SUPERSEDED"] as const;

function invalid(): never { throw new Error("WORKLOAD_DETAIL_INVALID"); }
function record(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value)) return invalid();
  return value as Record<string, unknown>;
}
function text(value: unknown): string {
  if (typeof value !== "string" || !value.trim() || value.trim() !== value) return invalid();
  return value;
}
function positiveInteger(value: unknown): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value <= 0) return invalid();
  return value;
}
function flag(value: unknown): boolean {
  if (typeof value !== "boolean") return invalid();
  return value;
}
function timestamp(value: unknown) {
  const raw = text(value);
  // The Go read handler formats RFC3339Nano. Date.parse alone also accepts
  // incomplete dates, normalized invalid days and loses sub-ms precision.
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(raw);
  if (!match) return invalid();
  const [, y, m, d, h, min, sec, fraction = "", zone] = match;
  const year = Number(y), month = Number(m), day = Number(d);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  if (month < 1 || month > 12 || day < 1 || day > days[month - 1] ||
      Number(h) > 23 || Number(min) > 59 || Number(sec) > 59) return invalid();
  const milliseconds = Date.parse(`${y}-${m}-${d}T${h}:${min}:${sec}${zone}`);
  if (!Number.isFinite(milliseconds)) return invalid();
  return { raw, nanos: BigInt(milliseconds) * 1_000_000n + BigInt(fraction.padEnd(9, "0")) };
}
function phase<T extends string>(value: unknown, known: readonly T[]): T | "UNKNOWN" {
  const raw = text(value);
  return known.find(item => item === raw) ?? "UNKNOWN";
}
function history<T>(value: unknown, read: (row: Record<string, unknown>) => T, identity: (row: T) => string): T[] {
  if (!Array.isArray(value) || value.length > 100) return invalid();
  const seen = new Set<string>();
  return value.map(raw => {
    const row = read(record(raw));
    const id = identity(row);
    if (seen.has(id)) return invalid();
    seen.add(id);
    return row;
  });
}

export function projectWorkloadDetail(value: unknown, scope: { projectID: string; workloadID: string }) {
  const body = record(value);
  const raw = record(body.workload);
  if (text(raw.project_id) !== text(scope.projectID) || text(raw.workload_id) !== text(scope.workloadID)) return invalid();
  const generation = positiveInteger(raw.desired_generation);
  const created = timestamp(raw.created_at), updated = timestamp(raw.updated_at);
  if (updated.nanos < created.nanos) return invalid();
  const workload = {
    workload_id: text(raw.workload_id), project_id: text(raw.project_id),
    desired_generation: generation, version: positiveInteger(raw.version),
    desired_state: phase(raw.desired_state, ["ACTIVE", "DELETE_REQUESTED"] as const),
    observed_phase: phase(raw.observed_phase, workloadPhases),
    latest_allocation_id: raw.latest_allocation_id === undefined ? undefined : text(raw.latest_allocation_id),
    created_at: created.raw, updated_at: updated.raw,
  };
  const historyGeneration = (value: unknown) => {
    const item = positiveInteger(value);
    return item <= generation ? item : invalid();
  };
  const allocations = history(body.allocations, row => ({
    allocation_id: text(row.allocation_id), provider_id: text(row.provider_id), pool_id: text(row.pool_id),
    desired_generation: historyGeneration(row.desired_generation), version: positiveInteger(row.version),
    phase: phase(row.phase, allocationPhases),
  }), row => row.allocation_id);
  const operations = history(body.operations, row => ({
    compute_operation_id: text(row.compute_operation_id), provider_id: text(row.provider_id),
    allocation_id: row.allocation_id === undefined ? undefined : text(row.allocation_id),
    desired_generation: historyGeneration(row.desired_generation), version: positiveInteger(row.version),
    operation_kind: phase(row.operation_kind, ["CREATE", "UPDATE", "DELETE"] as const),
    status: phase(row.status, operationStatuses),
    cleanup_required: row.cleanup_required === undefined ? false : flag(row.cleanup_required),
    reconcile_required: row.reconcile_required === undefined ? false : flag(row.reconcile_required),
  }), row => row.compute_operation_id);
  const historyTruncated = flag(body.history_truncated);
  const latestAllocation = allocations.find(row => row.allocation_id === workload.latest_allocation_id);
  const latestAllocationEvidence = latestAllocation ? "PRESENT"
    : workload.latest_allocation_id === undefined ? "NOT_REFERENCED"
      : historyTruncated ? "HISTORY_TRUNCATED" : "REFERENCE_UNVERIFIED";
  return {
    workload, allocations, operations, history_truncated: historyTruncated,
    latestAllocation, latestAllocationEvidence,
    // This read contract provides persisted phases, not external evidence.
    executionEvidence: { queued: "UNKNOWN", admitted: "UNKNOWN", placed: "UNKNOWN", deviceAssigned: "UNKNOWN", running: "UNKNOWN", release: "UNKNOWN" } as const,
  };
}
