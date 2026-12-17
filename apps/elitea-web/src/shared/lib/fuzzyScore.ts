/**
 * A forgiving title match, shared by the wiki page tree's filter (issue 3984)
 * and the wiki search palette's page group (issue 3988): a query matches a
 * title when its characters appear in it IN ORDER, case- and
 * accent-insensitively — `rqfl` finds "Request flow".
 *
 * The score ranks matches: a contiguous run, a match at the start of a word
 * and the query as one unbroken run count for more, so "router" ranks
 * "Router" above "Request handling outer".
 *
 * In `shared/lib` because two features use it, and a feature may not import
 * another.
 */

/** Lower case, accents removed: `Résumé` → `resume`. */
function foldText(value: string): string {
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
  const needle = foldText(query.trim());
  if (needle === '') return 0;
  const haystack = foldText(text);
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
