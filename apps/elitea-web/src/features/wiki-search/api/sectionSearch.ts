/**
 * The ⌘K palette's server search (issue 3994 L3): the E2 section index (#3991)
 * through the `wikis_query` toolkit's `search_wiki`, ranked by keywords and,
 * where the run carries an embedding grant (#4069), by meaning.
 */
import { parseSectionHits, type ServerSectionHit } from '../lib/remoteHits';
import { runWikiQueryTool, type WikiQueryTarget } from './wikiQueryTool';

/** Sections asked for: the palette shows those the local index did not already find. */
const SECTION_LIMIT = 8;

export async function searchSections(target: WikiQueryTarget, query: string, signal?: AbortSignal): Promise<ServerSectionHit[]> {
  const text = await runWikiQueryTool(target, 'search_wiki', { query, k: SECTION_LIMIT }, signal);
  return parseSectionHits(text);
}
