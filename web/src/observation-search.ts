import type { ObservationItem, ObservationStatus } from "./observation";

// Search the verified snapshot without changing its values, order or provenance.
export function filterObservationItems<T extends Pick<ObservationItem, "resource" | "reported_quantity">>(
  items: readonly T[], query: string,
): readonly T[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return items;
  return items.filter((item) => [
    item.resource.name,
    item.resource.cluster_id,
    item.reported_quantity?.resource_name ?? "",
  ].some((value) => value.toLowerCase().includes(needle)));
}

export interface ObservationFilters {
  query: string;
  cluster: string;
  status: ObservationStatus | "";
  resourceName: string;
}

export const emptyObservationFilters: ObservationFilters = {
  query: "", cluster: "", status: "", resourceName: "",
};

// Facets are exact identifiers. Status must come from the same freshness-aware
// display rule as the row badge, not directly from the source status field.
export function filterObservationRows<T extends Pick<ObservationItem, "resource" | "reported_quantity">>(
  items: readonly T[], filters: ObservationFilters, statusOf: (item: T) => ObservationStatus,
): readonly T[] {
  const searched = filterObservationItems(items, filters.query);
  if (!filters.cluster && !filters.status && !filters.resourceName) return searched;
  return searched.filter((item) =>
    (!filters.cluster || item.resource.cluster_id === filters.cluster) &&
    (!filters.status || statusOf(item) === filters.status) &&
    (!filters.resourceName || item.reported_quantity?.resource_name === filters.resourceName));
}

// Keep a selected identifier visible when a newer snapshot no longer reports
// it. Do not silently widen an active filter or mislabel it as "all".
export function observationFacetOptions(values: readonly string[], selected: string) {
  const present = new Set(values.filter(Boolean));
  const choices = new Set(present);
  if (selected) choices.add(selected);
  return [...choices].sort().map(value => ({ value, missing: !present.has(value) }));
}
