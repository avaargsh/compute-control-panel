export type GPUReferenceSummary =
  | { state: 'UNKNOWN' | 'STALE' | 'CONFLICT' }
  | { state: 'MATCHED_REFERENCES'; counts: { same_resource_plugin_references: number; namespace_claim_references: number } };

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function counter(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0 && value <= 65536;
}

// This endpoint reports positive scoped references, never physical devices.
export function parseGPUReference(value: unknown): GPUReferenceSummary {
  const invalid = () => new Error('GPU_REFERENCE_INVALID');
  if (!record(value)) throw invalid();
  const state = value.state;
  if (state === 'UNKNOWN' || state === 'STALE' || state === 'CONFLICT') {
    if (Object.keys(value).length !== 1) throw invalid();
    return { state };
  }
  if (state !== 'MATCHED_REFERENCES' || Object.keys(value).length !== 2 || !record(value.counts)) throw invalid();
  const counts = value.counts;
  const plugin = counts.same_resource_plugin_references;
  const claim = counts.namespace_claim_references;
  if (Object.keys(counts).length !== 2 || !counter(plugin) || !counter(claim) || plugin + claim === 0 || plugin + claim > 65536) throw invalid();
  return { state, counts: { same_resource_plugin_references: plugin, namespace_claim_references: claim } };
}
