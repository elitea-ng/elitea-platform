/**
 * A code citation chip inside page text opens the code peek (issue 3994 L1)
 * instead of the code host. The chips there are sanitised HTML links, not
 * React elements, so the click is delegated from the page, and the link is
 * matched back to its citation by its href (`citationHref` built it).
 *
 * A modified click stays the browser's: a new tab still opens the code host.
 */
import { useEffect, useRef } from 'react';

import { parseWikiDocument } from '@/entities/wiki';

import { useReaderActions } from '../model/readerActions';
import { citationHref, type CitationSource, type WikiCitation } from './citationMarkup';

/** Each linked file citation of `markdown`, by the href its chip carries. */
export function citationsByHref(markdown: string, wiki: CitationSource): Map<string, WikiCitation> {
  const byHref = new Map<string, WikiCitation>();
  for (const citation of parseWikiDocument(markdown).citations) {
    const href = citationHref(citation, wiki);
    if (href !== null && !byHref.has(href)) byHref.set(href, citation);
  }
  return byHref;
}

function isBrowserClick(event: MouseEvent): boolean {
  return event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey;
}

export function useCodePeekChips(
  ref: React.RefObject<HTMLElement | null>,
  markdown: string,
  wiki: CitationSource,
): void {
  const { peek } = useReaderActions();
  const latest = useRef({ peek, markdown, wiki });
  latest.current = { peek, markdown, wiki };
  useEffect(() => {
    const root = ref.current;
    if (root === null) return undefined;
    const onClick = (event: MouseEvent) => {
      const open = latest.current.peek;
      if (open === undefined || event.defaultPrevented || isBrowserClick(event)) return;
      const chip = event.target instanceof Element ? event.target.closest('a[href]') : null;
      if (chip === null || chip.querySelector('cite') === null) return;
      const citation = citationsByHref(latest.current.markdown, latest.current.wiki).get(
        chip.getAttribute('href') ?? '',
      );
      if (citation === undefined) return;
      event.preventDefault();
      open(citation);
    };
    root.addEventListener('click', onClick);
    return () => {
      root.removeEventListener('click', onClick);
    };
  }, [ref]);
}
