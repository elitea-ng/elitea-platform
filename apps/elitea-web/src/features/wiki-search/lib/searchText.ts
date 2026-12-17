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

/** An HTML-like tag or an engine marker (`<code_source: …>`, `<wiki_page: …>`); never `a < b` or `Map<K, V>`. */
const TAG = /<\/?[a-zA-Z][\w:-]*(?:\s[^<>\n]*)?>/g;
/** The engine's citation markers, which also appear inside code (`// From: <code_source: …>`). */
const MARKER = /<(?:[a-z_]+_source|wiki_page):[^>\n]*>/gi;
const FENCE = /^\s{0,3}(?:```|~~~)/;

/** Prose outside code: links to their text, tags and list/heading/quote markers gone. */
function proseText(text: string): string {
  return text
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(TAG, ' ')
    .replace(/^\s{0,3}(?:#{1,6}\s+|>\s?|[-*+]\s+|\d+[.)]\s+)/, '');
}

/** One line's text: code (a fenced line, or an inline `span`) keeps everything but the citation markers. */
function lineText(line: string, inCode: boolean): string {
  const unmarked = line.replace(MARKER, ' ');
  if (inCode) return unmarked;
  return unmarked
    .split('`')
    .map((part, index) => (index % 2 === 1 ? part : proseText(part)))
    .join(' ');
}

/**
 * The prose of a markdown section: citation markers, link targets and markup
 * removed, whitespace collapsed. What remains is what the reader renders as
 * words, so a snippet never shows `<code_source: …>` or `](http…`. Code keeps
 * its text: `Vec<RouterConfig>` and `a < b && c > d` stay searchable.
 */
export function plainText(markdown: string): string {
  let inCode = false;
  const lines: string[] = [];
  for (const line of markdown.split('\n')) {
    if (FENCE.test(line)) {
      inCode = !inCode;
      continue;
    }
    lines.push(lineText(line, inCode));
  }
  return lines
    .join(' ')
    .replace(/[`*_~|]+/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
}
