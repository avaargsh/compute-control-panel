const PAGE_SIZE = 25;

// Slice only the currently verified (and already filtered) snapshot. Do not
// reorder, clone or reinterpret its records or request more authority.
export function paginateObservationItems<T>(items: readonly T[], requestedPage: number) {
  const pageCount = Math.max(1, Math.ceil(items.length / PAGE_SIZE));
  const validPage = Number.isSafeInteger(requestedPage) && requestedPage > 0 ? requestedPage : 1;
  const page = Math.min(validPage, pageCount);
  const start = (page - 1) * PAGE_SIZE;
  return { page, pageCount, rows: items.slice(start, start + PAGE_SIZE) };
}
