/**
 * The page tree's filter (issue 3984). The matcher itself is
 * `shared/lib/fuzzyScore`, shared with the wiki search palette (issue 3988).
 */
import { fuzzyScore } from '@/shared/lib/fuzzyScore';

import type { WikiTree, WikiTreeSection } from './wikiTree';

/**
 * The tree narrowed to pages whose title matches. A section whose own title
 * matches keeps all its pages — "Architecture" should find the whole section.
 */
export function filterWikiTree(tree: WikiTree, query: string, overviewTitle: string): WikiTree {
  if (query.trim() === '') return tree;
  const overview = tree.overview !== null && fuzzyScore(query, overviewTitle) !== null ? tree.overview : null;
  const sections: WikiTreeSection[] = [];
  for (const section of tree.sections) {
    const sectionMatches = section.title !== '' && fuzzyScore(query, section.title) !== null;
    const pages = sectionMatches
      ? section.pages
      : section.pages.filter((page) => fuzzyScore(query, page.title) !== null);
    if (pages.length > 0) sections.push({ ...section, pages });
  }
  const order = [...(overview === null ? [] : [overview]), ...sections.flatMap((section) => section.pages)];
  return { overview, sections, order };
}
