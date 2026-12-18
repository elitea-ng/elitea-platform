/**
 * Two wiki versions, page by page (issue 3994 L2): which pages the newer one
 * added, which it removed, and which both have.
 *
 * A PAGE IS MATCHED BY ITS PATH UNDER `wiki_pages/`, not by its object key.
 * Since versioned page keys (#3985) each version keeps its own bodies under
 * `{wiki_id}/versions/{wiki_version_id}/wiki_pages/…`, so the same page has a
 * different key in every version; the path below `wiki_pages/` (the tree's
 * page id, `architecture/router`) is what stays the same. Whether a page both
 * versions have CHANGED needs the two bodies, which is `pageStatus`'s job.
 *
 * OLDER TO NEWER. Whichever version is open, a comparison reads from the older
 * one to the newer one, so "added" always means "new in the later run".
 */
import type { WikiManifest } from '@/entities/wiki';

/** One page of one version: the id it is matched by, its title, the key its body is read from. */
export interface VersionPage {
  readonly id: string;
  readonly title: string;
  readonly key: string;
}

/** A page of the comparison: in one version, the other, or both. */
export interface PagePair {
  readonly id: string;
  readonly title: string;
  /** The page's key in the older version; null when the newer one added it. */
  readonly fromKey: string | null;
  /** The page's key in the newer version; null when the newer one removed it. */
  readonly toKey: string | null;
}

export type PageStatus = 'added' | 'removed' | 'changed' | 'unchanged' | 'pending' | 'unreadable';

const WIKI_PAGES = 'wiki_pages/';

/** `…/wiki_pages/architecture/router.md` → `architecture/router`. */
export function pageIdOf(key: string): string {
  const at = key.lastIndexOf(WIKI_PAGES);
  const relative = at >= 0 ? key.slice(at + WIKI_PAGES.length) : key;
  return relative.replace(/\.md$/i, '');
}

function fileTitle(id: string): string {
  const last = id.split('/').pop() ?? id;
  return last.replace(/[-_]+/g, ' ').trim() || id;
}

/** A failed page is an empty object (#3985): it has no body to compare, so it is left out. */
function entryOf(page: NonNullable<WikiManifest['pages']>[number]): VersionPage | null {
  if (typeof page === 'string') {
    return page === '' ? null : { id: pageIdOf(page), title: fileTitle(pageIdOf(page)), key: page };
  }
  if (typeof page.key !== 'string' || page.key === '' || page.status === 'failed') return null;
  const id = pageIdOf(page.key);
  return { id, title: page.title !== undefined && page.title !== '' ? page.title : fileTitle(id), key: page.key };
}

/** The readable pages of one version, in the manifest's order; the first of a repeated id wins. */
export function versionPages(manifest: WikiManifest): VersionPage[] {
  const seen = new Set<string>();
  const pages: VersionPage[] = [];
  for (const raw of manifest.pages ?? []) {
    const page = entryOf(raw);
    if (page === null || seen.has(page.id)) continue;
    seen.add(page.id);
    pages.push(page);
  }
  return pages;
}

/** Every page of either version: the newer one's order first, then what it removed. */
export function pairPages(from: readonly VersionPage[], to: readonly VersionPage[]): PagePair[] {
  const older = new Map(from.map((page) => [page.id, page]));
  const newer = new Set(to.map((page) => page.id));
  const pairs: PagePair[] = to.map((page) => ({
    id: page.id,
    title: page.title,
    fromKey: older.get(page.id)?.key ?? null,
    toKey: page.key,
  }));
  for (const page of from) {
    if (!newer.has(page.id)) pairs.push({ id: page.id, title: page.title, fromKey: page.key, toKey: null });
  }
  return pairs;
}

/** What one body read gives: the text, null for an object that is not text, undefined while it loads. */
type Body = string | null | undefined;

/** A pair's status, once both bodies are known; `pending` until then. */
export function pageStatus(pair: PagePair, fromText: Body, toText: Body): PageStatus {
  if (pair.fromKey === null) return 'added';
  if (pair.toKey === null) return 'removed';
  if (fromText === undefined || toText === undefined) return 'pending';
  if (fromText === null || toText === null) return 'unreadable';
  return fromText === toText ? 'unchanged' : 'changed';
}

/** The count of each status, for the summary line. */
export function statusCounts(statuses: readonly PageStatus[]): Record<PageStatus, number> {
  const counts: Record<PageStatus, number> = { added: 0, removed: 0, changed: 0, unchanged: 0, pending: 0, unreadable: 0 };
  for (const status of statuses) counts[status] += 1;
  return counts;
}

/**
 * The older and the newer of two versions, by `created_at`. Versions with no
 * readable time keep the order they were given in (the open one first).
 */
export function orderVersions(a: WikiManifest, b: WikiManifest): { readonly from: WikiManifest; readonly to: WikiManifest } {
  const at = (wiki: WikiManifest) => {
    const ms = wiki.created_at === undefined ? Number.NaN : Date.parse(wiki.created_at);
    return Number.isNaN(ms) ? null : ms;
  };
  const left = at(a);
  const right = at(b);
  if (left !== null && right !== null && left > right) return { from: b, to: a };
  return { from: a, to: b };
}
