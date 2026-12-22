/**
 * The `placeholderData` of a paged admin list: keep the current page on screen
 * while ANOTHER PAGE of the same list loads, and nothing else.
 *
 * Without it every page change blanks the table and drops the total to zero, so
 * the pager vanishes under the pointer. Keeping the rows across a filter change
 * too would be worse: for a moment the 24-hour figures would stand under "7d".
 *
 * Two keys name the same list when they differ only in a `limit` or an `offset`
 * member, so a paged query carries those two inside an object of its key.
 */
function listOf(queryKey: readonly unknown[]): string {
  return JSON.stringify(queryKey, (name, value: unknown) =>
    name === 'limit' || name === 'offset' ? undefined : value,
  );
}

export function keepWhilePaging(queryKey: readonly unknown[]) {
  const list = listOf(queryKey);
  return <T>(previous: T | undefined, previousQuery: { readonly queryKey: readonly unknown[] } | undefined): T | undefined =>
    previousQuery !== undefined && listOf(previousQuery.queryKey) === list ? previous : undefined;
}
