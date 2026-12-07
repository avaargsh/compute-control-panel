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

export interface ObservationItem {
  project_id: string;
  resource: ResourceRef;
  // Optional external evidence requires independent verification before rendering.
  reported_quantity?: unknown;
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

const statuses = new Set<ObservationStatus>([
  "AVAILABLE",
  "DEGRADED",
  "UNAVAILABLE",
  "UNKNOWN",
  "STALE",
]);

// The same collision-free identity is used for wire uniqueness and React rows.
export function logicalKey(item: ObservationItem): string {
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
      typeof value.generated_at !== "string" || !Number.isFinite(Date.parse(value.generated_at)) ||
      !Array.isArray(value.items)) {
    throw new Error("invalid observation snapshot");
  }

  const seen = new Set<string>();
  for (const raw of value.items) {
    if (!isRecord(raw) || !isRecord(raw.resource)) {
      throw new Error("invalid observation item");
    }
    const resource = raw.resource;
    if (typeof raw.project_id !== "string" || !raw.project_id.trim() ||
        typeof resource.cluster_id !== "string" || !resource.cluster_id.trim() ||
        (resource.kind !== "Node" && resource.kind !== "NodeGPUResource") ||
        typeof resource.name !== "string" || !resource.name.trim() ||
        ["namespace", "uid", "node_uid", "resource_version"].some((key) =>
          resource[key] !== undefined && typeof resource[key] !== "string") ||
        typeof raw.status !== "string" || !statuses.has(raw.status as ObservationStatus) ||
        typeof raw.source !== "string" ||
        typeof raw.observed_at !== "string" ||
        typeof raw.expires_at !== "string") {
      throw new Error("invalid observation item");
    }
    const identity = logicalKey(raw as unknown as ObservationItem);
    if (seen.has(identity)) throw new ObservationConflictError();
    seen.add(identity);
  }

  return value as unknown as ObservationSnapshot;
}

export function deriveFreshness(item: ObservationItem, now: Date): Freshness {
  const observed = Date.parse(item.observed_at);
  const expires = Date.parse(item.expires_at);
  const current = now.getTime();

  if (!Number.isFinite(observed) || !Number.isFinite(expires) ||
      expires <= observed || current < observed) {
    return "UNKNOWN";
  }
  if (item.status === "STALE" || current >= expires) return "STALE";
  return "CURRENT";
}

export function deriveDisplayStatus(item: ObservationItem, now: Date): ObservationStatus {
  const freshness = deriveFreshness(item, now);
  if (freshness === "STALE") return "STALE";
  if (freshness === "UNKNOWN") return "UNKNOWN";
  // Node.status extended-resource quantities are not physical device state.
  if (item.resource.kind === "NodeGPUResource") return "UNKNOWN";
  return statuses.has(item.status) ? item.status : "UNKNOWN";
}

type VerifiedCounters = { resourceName: string; capacity: string; allocatable: string };

export type QuantityState =
  | ({ kind: "VALID" } & VerifiedCounters)
  | { kind: "UNVERIFIED"; resourceName?: string; reason: "MISSING_OR_INVALID_QUANTITY" }
  | ({ kind: "CONFLICT"; reason: "ALLOCATABLE_EXCEEDS_CAPACITY" } & VerifiedCounters);

export function deriveQuantityState(quantity: unknown): QuantityState {
  const resourceName = isRecord(quantity) && typeof quantity.resource_name === "string"
    ? quantity.resource_name
    : undefined;
  if (!isRecord(quantity) ||
      resourceName === undefined || !/^[A-Za-z0-9.-]+\/[A-Za-z0-9._-]+$/.test(resourceName) ||
      typeof quantity.capacity !== "string" || !/^[0-9]+$/.test(quantity.capacity) ||
      typeof quantity.allocatable !== "string" || !/^[0-9]+$/.test(quantity.allocatable)) {
    return { kind: "UNVERIFIED", resourceName, reason: "MISSING_OR_INVALID_QUANTITY" };
  }

  const { capacity, allocatable } = quantity;
  // Preserve raw validated counters, including contradictory reports, without
  // ever coercing non-string wire values or rounding large integers.
  const counters = { resourceName, capacity, allocatable };
  if (BigInt(allocatable) > BigInt(capacity)) {
    return { kind: "CONFLICT", reason: "ALLOCATABLE_EXCEEDS_CAPACITY", ...counters };
  }
  return { kind: "VALID", ...counters };
}
