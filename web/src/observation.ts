import { parseRFC3339Nano } from "./timestamp";

export type ObservationMode = "demo" | "live";
export type ObservationStatus = "AVAILABLE" | "DEGRADED" | "UNAVAILABLE" | "UNKNOWN" | "STALE";
export type Freshness = "CURRENT" | "UNKNOWN" | "STALE";

export interface ResourceRef {
  cluster_id: string;
  namespace?: string;
  kind: "Node" | "NodeGPUResource";
  name: string;
  uid?: string;
  node_uid?: string;
  resource_version?: string;
}

export interface ReportedQuantity {
  resource_name: string;
  capacity: string;
  allocatable: string;
}

export interface ObservationItem {
  project_id: string;
  resource: ResourceRef;
  reported_quantity?: ReportedQuantity;
  status: ObservationStatus;
  reason_code?: string;
  message?: string;
  source: string;
  source_revision?: string;
  observed_at: string;
  expires_at: string;
}

export interface ObservationSnapshot {
  data_mode: ObservationMode;
  generated_at: string;
  items: ObservationItem[];
}

export class ObservationConflictError extends Error {
  readonly code = "OBSERVATION_CONFLICT";

  constructor(message = "duplicate logical observation identity") {
    super(message);
    this.name = "ObservationConflictError";
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isOptionalString(value: unknown): boolean {
  return value === undefined || typeof value === "string";
}

function isReportedQuantity(value: unknown): value is ReportedQuantity {
  return isRecord(value) &&
    typeof value.resource_name === "string" &&
    typeof value.capacity === "string" &&
    typeof value.allocatable === "string";
}

const statuses = new Set<ObservationStatus>([
  "AVAILABLE",
  "DEGRADED",
  "UNAVAILABLE",
  "UNKNOWN",
  "STALE",
]);

// Use one unambiguous tuple for both snapshot validation and React row keys.
export function observationIdentity(item: ObservationItem): string {
  return JSON.stringify([
    item.project_id,
    item.resource.cluster_id,
    item.resource.namespace ?? "",
    item.resource.kind,
    item.resource.name,
  ]);
}

// Validate the wire shape and reject duplicate logical resources. UID and
// resourceVersion are evidence fields, not part of the logical identity.
export function validateSnapshot(value: unknown): ObservationSnapshot {
  if (!isRecord(value) ||
      (value.data_mode !== "demo" && value.data_mode !== "live") ||
      typeof value.generated_at !== "string" ||
      !Array.isArray(value.items)) {
    throw new Error("invalid observation snapshot");
  }

  const seen = new Set<string>();
  for (const raw of value.items) {
    if (!isRecord(raw) || !isRecord(raw.resource)) {
      throw new Error("invalid observation item");
    }
    const resource = raw.resource;
    if (typeof raw.project_id !== "string" || !raw.project_id ||
        typeof resource.cluster_id !== "string" || !resource.cluster_id ||
        (resource.kind !== "Node" && resource.kind !== "NodeGPUResource") ||
        typeof resource.name !== "string" || !resource.name ||
        !isOptionalString(resource.namespace) ||
        !isOptionalString(resource.uid) ||
        !isOptionalString(resource.node_uid) ||
        !isOptionalString(resource.resource_version) ||
        (raw.reported_quantity !== undefined && !isReportedQuantity(raw.reported_quantity)) ||
        typeof raw.status !== "string" || !statuses.has(raw.status as ObservationStatus) ||
        typeof raw.source !== "string" ||
        !isOptionalString(raw.reason_code) ||
        !isOptionalString(raw.message) ||
        !isOptionalString(raw.source_revision) ||
        typeof raw.observed_at !== "string" ||
        typeof raw.expires_at !== "string") {
      throw new Error("invalid observation item");
    }
    const identity = observationIdentity(raw as unknown as ObservationItem);
    if (seen.has(identity)) throw new ObservationConflictError();
    seen.add(identity);
  }

  return value as unknown as ObservationSnapshot;
}

// Go time.Time's zero instant is missing observation evidence, not a historical
// observation. Compare instants so offset representations of zero are rejected.
export function parseObservationTime(value: unknown) {
  const parsed = parseRFC3339Nano(value);
  return parsed && parsed.nanos !== -62_135_596_800_000_000_000n ? parsed : undefined;
}

export function deriveFreshness(item: ObservationItem, now: Date): Freshness {
  const observed = parseObservationTime(item.observed_at);
  const expires = parseObservationTime(item.expires_at);
  if (!observed || !expires || !Number.isFinite(now.getTime())) return "UNKNOWN";
  const current = BigInt(now.getTime()) * 1_000_000n;
  if (expires.nanos <= observed.nanos || current < observed.nanos) return "UNKNOWN";
  if (item.status === "STALE" || current >= expires.nanos) return "STALE";
  return "CURRENT";
}

// Browser timers use integer milliseconds. Round future wire-time boundaries up
// rather than missing a transition or displaying a future observation early.
export function nextFreshnessDelay(items: ObservationItem[], now: Date): number | undefined {
  if (!Number.isFinite(now.getTime())) return undefined;
  const current = BigInt(now.getTime()) * 1_000_000n;
  let next: bigint | undefined;
  for (const item of items) {
    for (const value of [item.observed_at, item.expires_at]) {
      const parsed = parseObservationTime(value);
      if (parsed && parsed.nanos > current && (next === undefined || parsed.nanos < next)) next = parsed.nanos;
    }
  }
  if (next === undefined) return undefined;
  const delay = (next - current + 999_999n) / 1_000_000n;
  return Number(delay > 2_147_483_647n ? 2_147_483_647n : delay);
}

export function deriveDisplayStatus(item: ObservationItem, now: Date): ObservationStatus {
  const freshness = deriveFreshness(item, now);
  if (freshness === "STALE") return "STALE";
  if (freshness === "UNKNOWN") return "UNKNOWN";
  // Node.status extended-resource quantities are not physical device state.
  if (item.resource.kind === "NodeGPUResource") return "UNKNOWN";
  return statuses.has(item.status) ? item.status : "UNKNOWN";
}

export type QuantityState =
  | { kind: "VALID"; capacity: string; allocatable: string }
  | { kind: "UNVERIFIED"; reason: "MISSING_OR_INVALID_QUANTITY" }
  | { kind: "CONFLICT"; reason: "ALLOCATABLE_EXCEEDS_CAPACITY" };

// Match the Node reader's uint64 bound, preserving the original decimal text.
// Bound the significant digits before conversion to avoid unbounded BigInt work.
function parseReportedQuantity(value: unknown): bigint | undefined {
  if (typeof value !== "string" || !/^[0-9]+$/.test(value)) return undefined;
  const digits = value.replace(/^0+/, "") || "0";
  if (digits.length > 20) return undefined;
  const parsed = BigInt(digits);
  return parsed <= 18_446_744_073_709_551_615n ? parsed : undefined;
}

export function formatQuantity(value: string | undefined): string {
  return value !== undefined && parseReportedQuantity(value) !== undefined ? value : "未上报或无效";
}

export function deriveQuantityState(quantity: ReportedQuantity | undefined): QuantityState {
  if (!isReportedQuantity(quantity) ||
      !/^[A-Za-z0-9.-]+\/[A-Za-z0-9._-]+$/.test(quantity.resource_name)) {
    return { kind: "UNVERIFIED", reason: "MISSING_OR_INVALID_QUANTITY" };
  }
  const capacity = parseReportedQuantity(quantity.capacity);
  const allocatable = parseReportedQuantity(quantity.allocatable);
  if (capacity === undefined || allocatable === undefined) {
    return { kind: "UNVERIFIED", reason: "MISSING_OR_INVALID_QUANTITY" };
  }

  if (allocatable > capacity) {
    return { kind: "CONFLICT", reason: "ALLOCATABLE_EXCEEDS_CAPACITY" };
  }
  return {
    kind: "VALID",
    capacity: quantity.capacity,
    allocatable: quantity.allocatable,
  };
}

// Individual reported counters remain evidence even when their pair is invalid.
// Neither the pair nor these source fields establishes physical GPU identity.
export function deriveGPUReportEvidence(item: ObservationItem) {
  return {
    quantity: deriveQuantityState(item.reported_quantity),
    capacity: formatQuantity(item.reported_quantity?.capacity),
    allocatable: formatQuantity(item.reported_quantity?.allocatable),
    source: item.source || "未上报",
    sourceRevision: item.source_revision || "未上报",
    reasonCode: item.reason_code || "未上报",
    message: item.message || "未上报",
  };
}
