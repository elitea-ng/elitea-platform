/**
 * The ⌘K palette's symbol search (issue 3994 L4), behind ONE function.
 *
 * TODAY'S SEARCH, BY THE OWNER'S DECISION: the DeepWiki engine's own symbol
 * search (`QueryService::search`: Postgres full-text search over the indexed
 * symbols, then a name match), run as the `wikis_query` toolkit's
 * `search_symbols` tool. ADR-0055 G3.5 (#2860) moves symbol search to
 * elitea-graph; when it lands, this function is the one thing that changes —
 * the palette, its rows and what a hit opens stay as they are.
 */
import { parseSymbolHits, type WikiSymbolHit } from '../lib/remoteHits';
import { runWikiQueryTool, type WikiQueryTarget } from './wikiQueryTool';

/** Symbols shown at most: a palette group, not a code search page. */
const SYMBOL_LIMIT = 8;

export async function searchSymbols(target: WikiQueryTarget, query: string, signal?: AbortSignal): Promise<WikiSymbolHit[]> {
  const text = await runWikiQueryTool(target, 'search_symbols', { query, k: SYMBOL_LIMIT }, signal);
  return parseSymbolHits(text);
}
