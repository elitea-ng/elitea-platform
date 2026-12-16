/**
 * The page tree's filter (issue 3984), exported for the wiki search (W4) to
 * reuse: a query matches a title when its characters appear in it IN ORDER,
 * case- and accent-insensitively — `rqfl` finds "Request flow".
 *
 * The score ranks matches: a contiguous run, a match at the start of a word
 * and the query as one unbroken run count for more, so "router" ranks
 * "Router" above "Request handling outer".
 */
import type { WikiTree, WikiTreeSection } from './wikiTree';

function fold(value: string): string {
  return value.normalize('NFKD').replace(/\p{M}/gu, '').toLowerCase();
}

const WORD_START = /[\s\-_/.]/;

/** Points for one matched character, given what came before it. */
function charScore(haystack: string, at: number, previous: number): number {
  let score = 1;
  if (at === previous + 1) score += 2;
  if (at === 0 || WORD_START.test(haystack.charAt(at - 1))) score += 3;
  return score;
}

/** The match score, or null when `query` is not a subsequence of `text`. An empty query matches everything at 0. */
export function fuzzyScore(query: string, text: string): number | null {
  const needle = fold(query.trim());
  if (needle === '') return 0;
  const haystack = fold(text);
  let score = 0;
  let previous = -2;
  let from = 0;
  for (const char of needle) {
    if (char === ' ') continue;
    const at = haystack.indexOf(char, from);
    if (at < 0) return null;
    score += charScore(haystack, at, previous);
    previous = at;
    from = at + 1;
  }
  // The greedy walk takes each character's FIRST occurrence, so a title that
  // holds the query as one run can score below a scattered one; the run wins.
  return haystack.includes(needle) ? score + needle.length * 2 : score;
}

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
