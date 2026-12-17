/**
 * The search words, highlighted in the page they opened (issue 3988), until
 * the next navigation.
 *
 * THROUGH THE CSS HIGHLIGHT API, not by wrapping text in `<mark>`: the page is
 * sanitised HTML the reader re-renders on every save, and rewriting its DOM
 * would fight that. A range over the text marks it without touching a node.
 * Where the API is missing the page simply shows no highlight.
 */
import { useEffect } from 'react';

/** The registered highlight's name; the reader's styles colour `::highlight(wiki-search-term)`. */
export const TERM_HIGHLIGHT = 'wiki-search-term';

interface HighlightRegistry {
  set: (name: string, highlight: unknown) => void;
  delete: (name: string) => void;
}

type HighlightConstructor = new (...ranges: Range[]) => unknown;

function registry(): { readonly highlights: HighlightRegistry; readonly Highlight: HighlightConstructor } | null {
  const scope = globalThis as unknown as { CSS?: { highlights?: HighlightRegistry }; Highlight?: HighlightConstructor };
  const highlights = scope.CSS?.highlights;
  return highlights === undefined || scope.Highlight === undefined ? null : { highlights, Highlight: scope.Highlight };
}

/** Lower case without accents, one character at a time so offsets stay the text node's. */
function fold(char: string): string {
  return char.normalize('NFKD').replace(/\p{M}/gu, '').toLowerCase();
}

const WORD = /[\p{L}\p{N}]/u;

/**
 * Where the words start a word in `text`, as [start, end) offsets of the text
 * itself. A word matches as a prefix (`rout` marks the start of `Router`).
 */
export function termOffsets(text: string, words: readonly string[]): [number, number][] {
  const chars = Array.from(text);
  const folded = chars.map(fold);
  const offsets: number[] = [];
  let at = 0;
  for (const char of chars) {
    offsets.push(at);
    at += char.length;
  }
  offsets.push(at);
  const out: [number, number][] = [];
  for (let i = 0; i < chars.length; i += 1) {
    if (i > 0 && WORD.test(chars[i - 1] ?? '')) continue;
    for (const word of words) {
      if (word === '' || !matchesAt(folded, i, word)) continue;
      out.push([offsets[i] ?? 0, offsets[i + Array.from(word).length] ?? at]);
      break;
    }
  }
  return out;
}

function matchesAt(folded: readonly string[], from: number, word: string): boolean {
  let joined = '';
  for (let i = from; i < folded.length && joined.length < word.length; i += 1) joined += folded[i];
  return joined.startsWith(word);
}

/** Ranges over every text node of `root` where a word starts a word. */
function rangesIn(root: HTMLElement, words: readonly string[]): Range[] {
  const ranges: Range[] = [];
  const walker = root.ownerDocument.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    for (const [start, end] of termOffsets(node.textContent ?? '', words)) {
      const range = root.ownerDocument.createRange();
      range.setStart(node, start);
      range.setEnd(node, end);
      ranges.push(range);
    }
  }
  return ranges;
}

/** Highlight `words` inside `container` while they are given; re-applied when the page text changes. */
export function useTermHighlight(
  container: React.RefObject<HTMLElement | null>,
  words: readonly string[],
  markdown: string,
): void {
  const key = words.join(' ');
  useEffect(() => {
    const api = registry();
    const root = container.current;
    if (api === null || root === null || key === '') return undefined;
    api.highlights.set(TERM_HIGHLIGHT, new api.Highlight(...rangesIn(root, key.split(' '))));
    return () => {
      api.highlights.delete(TERM_HIGHLIGHT);
    };
  }, [container, key, markdown]);
}
