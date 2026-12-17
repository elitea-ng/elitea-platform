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

import { hitSpans } from '@/features/wiki-search';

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

/**
 * Where the words start a word in `text`, as [start, end) offsets of the text
 * itself. A word matches as a prefix (`rout` marks the start of `Router`).
 * The search's own matcher, so a character that folds to several (`ﬁ`) or to
 * none (a combining accent) maps back onto exactly the text it came from.
 */
export function termOffsets(text: string, words: readonly string[]): [number, number][] {
  return hitSpans(text, words).map((span): [number, number] => [span.start, span.end]);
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
