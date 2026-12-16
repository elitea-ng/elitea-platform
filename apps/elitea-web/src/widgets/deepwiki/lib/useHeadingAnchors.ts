/**
 * The scroll to a deep link's heading (issue 3984).
 *
 * The heading ids themselves are written by the reader as it renders
 * (`Markdown`'s `headingAnchors`, issue 3986), from the document model's
 * slugs; this hook only brings the linked one into view.
 */
import { useEffect, useRef } from 'react';

/** The element with this id inside `container`, if it is rendered. */
function headingIn(container: HTMLElement, slug: string): HTMLElement | null {
  const element = container.ownerDocument.getElementById(slug);
  return element !== null && container.contains(element) ? element : null;
}

/**
 * After the page renders: bring the link's heading into view — or the top of
 * the page when the link names none, so opening another page does not land
 * halfway down it.
 *
 * The scroll happens once per page and slug. The same page re-rendered with
 * new text (a save, a diagram quick fix) keeps the reader's place.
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
    const place = `${pageKey}#${slug ?? ''}`;
    if (scrolledFor.current === place) return;
    const into = slug === null ? root : headingIn(root, slug);
    // A slug whose heading is not rendered yet waits for the next render.
    if (into === null) return;
    scrolledFor.current = place;
    if (typeof into.scrollIntoView === 'function') into.scrollIntoView({ block: 'start' });
  }, [container, pageKey, markdown, slug]);
}
