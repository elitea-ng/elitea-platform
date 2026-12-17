/**
 * The palette's rows and what the keys do to them (issue 3988). Pure, so the
 * keyboard contract is tested without a DOM:
 *
 *   ↑ / ↓            move (wrapping)
 *   Enter            open the active row
 *   ⌘Enter / Ctrl+Enter   send the query to Ask, whatever row is active
 *
 * Rows come in groups: pages whose title matches, sections whose text
 * matches, then what the SERVER found (issue 3994 L3/L4) — sections of the
 * wiki's index the local one did not, and code symbols — and ALWAYS last the
 * hand-off to Ask, the only row when nothing matches. Search navigates; Ask
 * answers.
 */
import { fuzzyScore } from '@/shared/lib/fuzzyScore';

import type { SearchPage } from './pageSections';
import type { ServerSectionHit, WikiSymbolHit } from './remoteHits';
import type { ContentHit } from './searchIndex';

export type SearchRow =
  | { readonly kind: 'page'; readonly page: SearchPage }
  | { readonly kind: 'content'; readonly hit: ContentHit }
  | { readonly kind: 'server'; readonly hit: ServerSectionHit; readonly pageTitle: string }
  | { readonly kind: 'symbol'; readonly hit: WikiSymbolHit }
  | { readonly kind: 'ask' };

/** What the server searches answered; empty until they do. */
interface RemoteRows {
  readonly sections: readonly ServerSectionHit[];
  readonly symbols: readonly WikiSymbolHit[];
}

const NO_REMOTE: RemoteRows = { sections: [], symbols: [] };

const PAGE_LIMIT = 6;

/** Pages whose title (or section title) matches, best first; the tree filter's own matcher. */
export function matchPages(pages: readonly SearchPage[], query: string): SearchPage[] {
  if (query.trim() === '') return [];
  return pages
    .map((page, index) => ({ page, index, score: fuzzyScore(query, page.title) ?? fuzzyScore(query, page.sectionTitle) }))
    .filter((match): match is { page: SearchPage; index: number; score: number } => match.score !== null)
    .sort((a, b) => b.score - a.score || a.index - b.index)
    .slice(0, PAGE_LIMIT)
    .map((match) => match.page);
}

/**
 * The server's sections worth a row: on a page of the OPEN version (the
 * index may hold another, and a row must open something), and not a section
 * the local index already listed. One row per section.
 */
function serverRows(pages: readonly SearchPage[], hits: readonly ContentHit[], sections: readonly ServerSectionHit[]): SearchRow[] {
  const titles = new Map(pages.map((page) => [page.id, page.title]));
  const seen = new Set(hits.map((hit) => `${hit.pageId}#${hit.slug ?? ''}`));
  const rows: SearchRow[] = [];
  for (const hit of sections) {
    const key = `${hit.pageId}#${hit.slug ?? ''}`;
    const pageTitle = titles.get(hit.pageId);
    if (pageTitle === undefined || seen.has(key)) continue;
    seen.add(key);
    rows.push({ kind: 'server', hit, pageTitle });
  }
  return rows;
}

/** Every row for `query`; none for an empty query. No Ask row where the wiki has no chat (`canAsk` false). */
export function searchRows(
  pages: readonly SearchPage[],
  hits: readonly ContentHit[],
  query: string,
  canAsk = true,
  remote: RemoteRows = NO_REMOTE,
): SearchRow[] {
  if (query.trim() === '') return [];
  const rows: SearchRow[] = [
    ...matchPages(pages, query).map((page): SearchRow => ({ kind: 'page', page })),
    ...hits.map((hit): SearchRow => ({ kind: 'content', hit })),
    ...serverRows(pages, hits, remote.sections),
    ...remote.symbols.map((hit): SearchRow => ({ kind: 'symbol', hit })),
  ];
  if (canAsk) rows.push({ kind: 'ask' });
  return rows;
}

export type SearchKeyAction =
  | { readonly type: 'move'; readonly index: number }
  | { readonly type: 'open'; readonly row: SearchRow }
  | { readonly type: 'ask' }
  | null;

interface KeyLike {
  readonly key: string;
  readonly metaKey: boolean;
  readonly ctrlKey: boolean;
  /** An IME is composing: its Enter commits the text, it does not open a row. */
  readonly isComposing: boolean;
}

/** What `event` does with `rows` and row `active` highlighted; null when the key is not the palette's. */
export function searchKeyAction(event: KeyLike, rows: readonly SearchRow[], active: number): SearchKeyAction {
  // 'Process' is the key an IME reports while it holds the keystroke.
  if (rows.length === 0 || event.isComposing || event.key === 'Process') return null;
  switch (event.key) {
    case 'ArrowDown':
      return { type: 'move', index: (active + 1) % rows.length };
    case 'ArrowUp':
      return { type: 'move', index: (active - 1 + rows.length) % rows.length };
    case 'Enter': {
      if (event.metaKey || event.ctrlKey) return rows.some((row) => row.kind === 'ask') ? { type: 'ask' } : null;
      const row = rows[active];
      return row === undefined ? null : { type: 'open', row };
    }
    default:
      return null;
  }
}

/** A row's identity across answers: the same row keeps it when rows arrive before it. */
export function rowKey(row: SearchRow, index: number): string {
  if (row.kind === 'page') return `page:${row.page.id}`;
  if (row.kind === 'content') return `content:${row.hit.pageId}#${row.hit.slug ?? ''}:${String(index)}`;
  if (row.kind === 'server') return `server:${row.hit.pageId}#${row.hit.slug ?? ''}`;
  if (row.kind === 'symbol') return `symbol:${row.hit.marker}:${row.hit.name}`;
  return 'ask';
}
