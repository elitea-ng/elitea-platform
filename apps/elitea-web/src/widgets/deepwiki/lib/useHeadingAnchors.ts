/**
 * Heading anchors for the rendered page, and the scroll to a deep link's
 * heading (issue 3984).
 *
 * The slugs come from the document model (`parseWikiDocument`), which slugs
 * the whole page in one pass; the reader renders the page as several runs
 * (text, diagrams), so it cannot number them itself. The rendered headings
 * are matched to the model's in order — a rendered heading's text STARTS WITH
 * the model's clean label (the label drops line ranges and markers the
 * renderer may still show) — and given the slug as their id.
 *
 * The reader's own renderer (W2, issue 3986) will write these ids as it
 * renders; until then they are set on the DOM after each render of the page.
 */
import { useEffect, useRef } from 'react';

import { parseWikiDocument } from '@/entities/wiki';

const HEADINGS = 'h1, h2, h3, h4, h5, h6';

function squash(text: string): string {
  return text
    .normalize('NFKC')
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, '');
}

/** Give each rendered heading its slug; returns the element of `slug`, if any. */
function assignHeadingIds(container: HTMLElement, markdown: string, slug: string | null): HTMLElement | null {
  const headings = parseWikiDocument(markdown).headings;
  const elements = Array.from(container.querySelectorAll<HTMLElement>(HEADINGS));
  let cursor = 0;
  let target: HTMLElement | null = null;
  for (const element of elements) {
    const text = squash(element.textContent ?? '');
    const index = headings.findIndex(
      (heading, at) => at >= cursor && squash(heading.label) !== '' && text.startsWith(squash(heading.label)),
    );
    if (index < 0) continue;
    const heading = headings[index];
    cursor = index + 1;
    if (heading === undefined) continue;
    element.id = heading.slug;
    if (heading.slug === slug) target = element;
  }
  return target;
}

/**
 * After the page renders: anchor its headings, then bring the link's heading
 * into view — or the top of the page when the link names none, so opening
 * another page does not land halfway down it.
 *
 * The scroll happens once per page and slug. The same page re-rendered with
 * new text (a save, a diagram quick fix) gets its ids again but keeps the
 * reader's place.
 */
export function useHeadingAnchors(
  container: React.RefObject<HTMLElement | null>,
  pageKey: string,
  markdown: string,
  slug: string | null,
): void {
  const scrolledFor = useRef<string | null>(null);
  useEffect(() => {
    const root = container.current;
    if (root === null) return;
    const target = assignHeadingIds(root, markdown, slug);
    const place = `${pageKey}#${slug ?? ''}`;
    if (scrolledFor.current === place) return;
    const into = target ?? (slug === null ? root : null);
    // A slug whose heading is not rendered yet waits for the next render.
    if (into === null) return;
    scrolledFor.current = place;
    if (typeof into.scrollIntoView === 'function') into.scrollIntoView({ block: 'start' });
  }, [container, pageKey, markdown, slug]);
}
