export interface ResourceListRow {
  name: string;
  cluster: string;
  status: string;
  search: readonly string[];
  resourceName?: string;
  identity?: string;
}

export interface ResourceListOptions {
  query: string;
  status: string;
  cluster?: string;
  resourceName?: string;
  descending: boolean;
  sourceOrder?: boolean;
  page: number;
  pageSize: number;
}

export const resourcePageSizes = [10, 20, 25, 50, 100] as const;
export const defaultResourcePageSize = 20;

// A missing selected identifier must remain explicit, not silently become all.
export function observationFacetOptions(values: readonly string[], selected: string) {
  const present = new Set(values.filter(Boolean));
  const choices = new Set(present);
  if (selected) choices.add(selected);
  return [...choices].sort().map(value => ({ value, missing: !present.has(value) }));
}

// Include only identifiers already visible in verified resource rows.
export function observationSearchFields(item: {
  resource: { uid?: string; node_uid?: string };
  reported_quantity?: { resource_name: string };
}): string[] {
  return [item.resource.uid ?? "", item.resource.node_uid ?? "", item.reported_quantity?.resource_name ?? ""];
}

export function matchesResourceText(fields: readonly string[], query: string): boolean {
  const needle = query.trim().toLowerCase();
  return fields.some((value) => value.toLowerCase().includes(needle));
}

export function selectResourceRows<T extends ResourceListRow>(rows: readonly T[], options: ResourceListOptions) {
  const matched = rows.filter((row) =>
    (!options.cluster || row.cluster === options.cluster) &&
    (!options.resourceName || row.resourceName === options.resourceName) &&
    (options.status === 'all' || row.status === options.status) &&
    matchesResourceText([row.name, row.cluster, ...row.search], options.query));
  const compare = (a: string, b: string) => a < b ? -1 : a > b ? 1 : 0;
  if (!options.sourceOrder) matched.sort((a, b) => (options.descending ? -1 : 1) *
    (compare(a.name, b.name) || compare(a.cluster, b.cluster) || compare(a.identity ?? "", b.identity ?? "")));
  const pageSize = Number.isSafeInteger(options.pageSize) && options.pageSize > 0 ? options.pageSize : defaultResourcePageSize;
  const pageCount = Math.max(1, Math.ceil(matched.length / pageSize));
  const page = Number.isSafeInteger(options.page) ? Math.min(pageCount, Math.max(1, options.page)) : 1;
  return { rows: matched.slice((page - 1) * pageSize, page * pageSize), total: matched.length, page, pageCount };
}
