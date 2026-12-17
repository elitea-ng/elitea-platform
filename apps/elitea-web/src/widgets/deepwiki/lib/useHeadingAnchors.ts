/**
 * The scroll to a deep link's heading (issue 3984).
 *
 * The heading ids themselves are written by the reader as it renders
 * (`Markdown`'s `headingAnchors`, issue 3986), from the document model's
 * slugs; this hook only brings the linked one into view.
 */
import { useEffect, useRef } from 'react';

/**
 * The element with this id inside `container`, if it is rendered.
 *
 * SEARCHED IN THE ARTICLE, NOT THE DOCUMENT. Slugs are page text ("overview",
 * "root"…), so another element of the app may carry the same id; a
 * document-wide lookup would find that one first and miss the heading.
 */
export function headingIn(container: HTMLElement, slug: string): HTMLElement | null {
  for (const element of container.querySelectorAll<HTMLElement>('[id]')) {
    if (element.id === slug) return element;
  }
  return null;
}

/** The attribute a heading carries while it flashes; the reader's styles animate it. */
export const FLASH_ATTRIBUTE = 'data-wiki-flash';
/** How long a heading reached from a search result flashes (issue 3988). */
const FLASH_MS = 1500;

/** Mark `heading` as flashing for FLASH_MS; the animation itself is CSS, off under reduced motion. */
function flash(heading: HTMLElement): void {
  heading.setAttribute(FLASH_ATTRIBUTE, 'true');
  setTimeout(() => {
    heading.removeAttribute(FLASH_ATTRIBUTE);
  }, FLASH_MS);
}

/**
 * After the page renders: bring the link's heading into view — or the top of
 * the page when the link names none, so opening another page does not land
 * halfway down it.
 *
 * The scroll happens once per page and slug. The same page re-rendered with
 * new text (a save, a diagram quick fix) keeps the reader's place.
 *
 * A JUMP from the search palette (issue 3988) carries a nonce: the same page
 * and heading chosen again scrolls again, and the heading flashes.
 */
export function useHeadingAnchors(
  container: React.RefObject<HTMLElement | null>,
  pageKey: string,
  markdown: string,
  slug: string | null,
  jump: number | null = null,
): void {
  const scrolledFor = useRef<string | null>(null);
  useEffect(() => {
    const root = container.current;
    if (root === null) return;
    const place = `${pageKey}#${slug ?? ''}@${String(jump ?? '')}`;
    if (scrolledFor.current === place) return;
    const into = slug === null ? root : headingIn(root, slug);
    // A slug whose heading is not rendered yet waits for the next render.
    if (into === null) return;
    scrolledFor.current = place;
    if (typeof into.scrollIntoView === 'function') into.scrollIntoView({ block: 'start' });
    if (jump !== null && slug !== null) flash(into);
  }, [container, pageKey, markdown, slug, jump]);
}
