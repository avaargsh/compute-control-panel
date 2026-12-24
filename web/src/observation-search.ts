import type { ObservationItem } from "./observation";
import { matchesResourceText, observationSearchFields } from "./resource-list";

// Search the verified snapshot without changing its values, order or provenance.
export function filterObservationItems<T extends Pick<ObservationItem, "resource" | "reported_quantity">>(
  items: readonly T[], query: string,
): readonly T[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return items;
  return items.filter((item) => matchesResourceText([
    item.resource.name,
    item.resource.cluster_id,
    ...observationSearchFields(item),
  ], needle));
}
