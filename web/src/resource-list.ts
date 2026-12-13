export interface ResourceListRow {
  name: string;
  cluster: string;
  status: string;
  search: readonly string[];
}

export interface ResourceListOptions {
  query: string;
  status: string;
  descending: boolean;
  page: number;
  pageSize: number;
}

export function selectResourceRows<T extends ResourceListRow>(rows: readonly T[], options: ResourceListOptions) {
  const query = options.query.trim().toLowerCase();
  const matched = rows.filter((row) =>
    (options.status === 'all' || row.status === options.status) &&
    [row.name, row.cluster, ...row.search].some((value) => value.toLowerCase().includes(query)));
  const compare = (a: string, b: string) => a < b ? -1 : a > b ? 1 : 0;
  matched.sort((a, b) => (options.descending ? -1 : 1) *
    (compare(a.name, b.name) || compare(a.cluster, b.cluster)));
  const pageSize = Math.max(1, Math.floor(options.pageSize));
  const pageCount = Math.max(1, Math.ceil(matched.length / pageSize));
  const page = Math.min(pageCount, Math.max(1, Math.floor(options.page)));
  return { rows: matched.slice((page - 1) * pageSize, page * pageSize), total: matched.length, page, pageCount };
}
