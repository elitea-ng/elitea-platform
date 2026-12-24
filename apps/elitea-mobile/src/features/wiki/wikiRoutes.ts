import type { WikiTree, WikiTreePage } from '@elitea/client-core/wiki';
import type { ObjectId } from '@/api/ids';

/**
 * The page a link names in the open version's tree, by tree id
 * (`architecture/router`) or by manifest key; the first page in reading
 * order when it names none. A page the version does not hold is null (the
 * reader says so rather than showing another page), with its neighbours for
 * the previous and next buttons.
 */
export function pageOf(tree: WikiTree, wanted: string | null): { page: WikiTreePage | null; previous: WikiTreePage | null; next: WikiTreePage | null } {
  const index = wanted === null || wanted === '' ? (tree.order.length > 0 ? 0 : -1) : tree.order.findIndex((page) => page.id === wanted || page.key === wanted);
  if (index < 0) return { page: null, previous: null, next: null };
  return { page: tree.order[index] ?? null, previous: tree.order[index - 1] ?? null, next: tree.order[index + 1] ?? null };
}

/** The web reader at a page (`/deepwiki/{toolkit}?page=`): where its diagrams are drawn. */
export function wikiWebUrl(origin: string, toolkitId: ObjectId, page: string): string {
  return `${origin}/deepwiki/${encodeURIComponent(String(toolkitId))}?page=${encodeURIComponent(page)}`;
}
