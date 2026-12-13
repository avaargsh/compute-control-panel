import type { ObservationItem } from "./observation";

// Search the verified snapshot without changing its values, order or provenance.
export function filterObservationItems<T extends Pick<ObservationItem, "resource" | "reported_quantity">>(
  items: readonly T[], query: string,
): readonly T[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return items;
  return items.filter((item) => [
    item.resource.name,
    item.resource.cluster_id,
    item.resource.uid ?? "",
    item.resource.node_uid ?? "",
    item.reported_quantity?.resource_name ?? "",
  ].some((value) => value.toLowerCase().includes(needle)));
}
