/**
 * A deep link into a wiki (issue 3984): `?page=<page id>#<heading slug>`.
 *
 * The page id is the tree's (`architecture/router`), not the object key: it
 * survives the move to versioned keys (issue 3985), and it reads as what it is.
 * The slug is the document model's (`entities/wiki` `parseWikiDocument`), the
 * same on every parse, so a link someone shared keeps landing on its heading.
 */

export interface WikiLink {
  readonly page: string | null;
  readonly slug: string | null;
}

export const EMPTY_WIKI_LINK: WikiLink = { page: null, slug: null };

/**
 * The link a URL's search and hash carry. The router parses search values as
 * JSON first, so a page named `2024` arrives as a number; it is read back as
 * the text it was.
 */
export function parseWikiLink(page: unknown, hash: string | undefined): WikiLink {
  const id = typeof page === 'number' ? String(page) : typeof page === 'string' ? page.trim() : '';
  const raw = (hash ?? '').replace(/^#/, '').trim();
  let slug = raw;
  try {
    slug = decodeURIComponent(raw);
  } catch {
    // A malformed escape is kept as written; it simply matches no heading.
  }
  return { page: id === '' ? null : id, slug: slug === '' ? null : slug };
}

/** The shareable URL of a link, on the page's own origin and path. */
export function wikiLinkUrl(base: string, link: WikiLink): string {
  const url = new URL(base);
  if (link.page === null) url.searchParams.delete('page');
  else url.searchParams.set('page', link.page);
  url.hash = link.slug === null ? '' : encodeURIComponent(link.slug);
  return url.toString();
}
