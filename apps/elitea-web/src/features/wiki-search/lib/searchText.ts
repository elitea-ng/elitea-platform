/**
 * Text as the wiki search sees it (issue 3988): the words a reader sees on the
 * page, folded so `Résumé`, `RESUME` and `resume` are one word.
 *
 * Pure and DOM-free: it runs in the search worker as well as on the page.
 */

/** Lower case, accents removed, one fold per character so a hit maps back onto the original text. */
function foldChar(char: string): string {
  return char.normalize('NFKD').replace(/\p{M}/gu, '').toLowerCase();
}

/** A word character: any letter or digit, in any script. */
const WORD_CHAR = /[\p{L}\p{N}]/u;

/** The folded words of `text`, in order (duplicates kept). */
export function tokenize(text: string): string[] {
  return foldText(text)
    .split(/[^\p{L}\p{N}]+/u)
    .filter((word) => word !== '');
}

/** `text` folded, with each folded character's index in the original. */
export function foldWithMap(text: string): { readonly folded: string; readonly origin: readonly number[] } {
  let folded = '';
  const origin: number[] = [];
  let index = 0;
  for (const char of text) {
    const piece = foldChar(char);
    for (let i = 0; i < piece.length; i += 1) origin.push(index);
    folded += piece;
    index += char.length;
  }
  return { folded, origin };
}

function foldText(text: string): string {
  return foldWithMap(text).folded;
}

/** Whether the folded character before `at` ends a word (or `at` is the start). */
export function isWordStart(folded: string, at: number): boolean {
  return at === 0 || !WORD_CHAR.test(folded.charAt(at - 1));
}

/**
 * The prose of a markdown section: citation markers, link targets and markup
 * removed, whitespace collapsed. What remains is what the reader renders as
 * words, so a snippet never shows `<code_source: …>` or `](http…`.
 */
export function plainText(markdown: string): string {
  return markdown
    .replace(/<[a-z_]+_source:[^>]*>/gi, ' ')
    .replace(/<wiki_page:[^>]*>/gi, ' ')
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/<[^>\n]+>/g, ' ')
    .replace(/^\s{0,3}(?:#{1,6}\s+|>\s?|[-*+]\s+|\d+[.)]\s+)/gm, '')
    .replace(/[`*_~|]+/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
}
