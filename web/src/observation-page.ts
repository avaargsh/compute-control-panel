import type { ObservationItem } from "./observation";

export type ObservationSort = "source" | "node-asc" | "node-desc";
export const observationPageSizes = [10, 25, 50, 100] as const;
export const defaultObservationPageSize = 25;

function compareText(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

// Node name first, then the remaining logical identity fields. Use code-unit
// ordering rather than browser locale, and never mutate the verified snapshot.
export function sortObservationRows<T extends Pick<ObservationItem, "resource" | "project_id">>(
  items: readonly T[], order: ObservationSort,
): readonly T[] {
  if (order === "source") return items;
  const direction = order === "node-desc" ? -1 : 1;
  return [...items].sort((a, b) => direction * (
    compareText(a.resource.name, b.resource.name) ||
    compareText(a.resource.cluster_id, b.resource.cluster_id) ||
    compareText(a.resource.namespace ?? "", b.resource.namespace ?? "") ||
    compareText(a.resource.kind, b.resource.kind) ||
    compareText(a.project_id, b.project_id)
  ));
}

export function pageObservationRows<T>(items: readonly T[], requestedPage: number, requestedSize: number) {
  const size = Number.isSafeInteger(requestedSize) && requestedSize > 0 ? requestedSize : defaultObservationPageSize;
  const pageCount = Math.max(1, Math.ceil(items.length / size));
  const page = Number.isSafeInteger(requestedPage) ? Math.max(1, Math.min(requestedPage, pageCount)) : 1;
  return { rows: items.slice((page - 1) * size, page * size), page, pageCount };
}
