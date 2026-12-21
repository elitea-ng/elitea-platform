/**
 * How the admin palette matches (issue 4202): case and diacritics are ignored,
 * every word of the query must be found, and a hit in the title outranks a hit
 * in the detail text (a field label, a key, an owner).
 *
 * Pure: no DOM, no i18n.
 */

/** `text` lower-cased with its accents removed (`Résumé` and `RESUME` are one word). */
export function foldText(text: string): string {
  return text.normalize('NFKD').replace(/\p{M}/gu, '').toLowerCase();
}

/** The words of a query, folded. */
function queryWords(query: string): string[] {
  return foldText(query)
    .split(/\s+/u)
    .filter((word) => word !== '');
}

/**
 * How well `query` matches an entry: `0` the title starts with the query, `1`
 * the title holds every word, `2` the words are found across the title and the
 * `extras`; `null` when a word is found nowhere. Lower ranks first.
 */
export function matchRank(query: string, title: string, extras: readonly string[] = []): number | null {
  const words = queryWords(query);
  if (words.length === 0) return null;
  const head = foldText(title);
  if (words.every((word) => head.includes(word))) {
    return head.startsWith(foldText(query).trim()) ? 0 : 1;
  }
  const all = [head, ...extras.map(foldText)];
  return words.every((word) => all.some((text) => text.includes(word))) ? 2 : null;
}

/** An item that matched, with the rank it matched at. */
interface Ranked<T> {
  readonly item: T;
  readonly rank: number;
}

/** The items of `items` that match, best first; ties keep their order. */
export function rankMatches<T>(
  query: string,
  items: readonly T[],
  textOf: (item: T) => { readonly title: string; readonly extras?: readonly string[] },
): T[] {
  const ranked: Ranked<T>[] = [];
  for (const item of items) {
    const { title, extras } = textOf(item);
    const rank = matchRank(query, title, extras);
    if (rank !== null) ranked.push({ item, rank });
  }
  return ranked.sort((a, b) => a.rank - b.rank).map((entry) => entry.item);
}
