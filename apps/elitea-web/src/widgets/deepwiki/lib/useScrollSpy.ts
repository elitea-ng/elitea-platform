/**
 * Which section the reader is in (issue 3986): the last heading whose top has
 * passed the top of the scroll container, give or take a small band.
 *
 * Measured on scroll, not with an IntersectionObserver: "the last heading
 * above the line" is a question about positions, and the observer answers a
 * different one (what is visible). The listener is passive and the work is a
 * handful of `getBoundingClientRect` calls on a page's headings.
 */
import { useEffect, useState } from 'react';

import { headingIn } from './useHeadingAnchors';

/** How far below the container's top a heading still counts as "reached", in CSS pixels. */
const BAND = 24;

/** The nearest ancestor that scrolls: the reader column, or the window. */
function scrollParent(element: HTMLElement): HTMLElement | null {
  for (let node = element.parentElement; node !== null; node = node.parentElement) {
    const { overflowY } = getComputedStyle(node);
    if (overflowY === 'auto' || overflowY === 'scroll') return node;
  }
  return null;
}

/** Whether the scroll container (or the window) cannot scroll further down. */
function atBottom(scroller: HTMLElement | null, root: HTMLElement): boolean {
  if (scroller !== null) return scroller.scrollTop > 0 && scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - 1;
  const page = root.ownerDocument.documentElement;
  return window.scrollY > 0 && window.scrollY + window.innerHeight >= page.scrollHeight - 1;
}

/**
 * The active slug for headings at these offsets from the container's top.
 * At the bottom of the scroll the last heading is active: a short final
 * section never reaches the top line, and would otherwise never light up.
 */
export function activeSlug(
  positions: readonly { readonly slug: string; readonly top: number }[],
  bottom = false,
): string | null {
  if (bottom && positions.length > 0) return positions[positions.length - 1]?.slug ?? null;
  let active: string | null = null;
  for (const { slug, top } of positions) {
    if (top > BAND) break;
    active = slug;
  }
  return active ?? positions[0]?.slug ?? null;
}

/**
 * The active slug, and a setter for it: a TOC click marks its entry at once,
 * not only when the smooth scroll it starts happens to end on the line.
 */
export function useScrollSpy(
  container: React.RefObject<HTMLElement | null>,
  slugs: readonly string[],
): readonly [string | null, (slug: string) => void] {
  const [active, setActive] = useState<string | null>(null);
  useEffect(() => {
    const root = container.current;
    if (root === null || slugs.length === 0) {
      setActive(null);
      return;
    }
    const scroller = scrollParent(root);
    const measure = () => {
      const origin = scroller === null ? 0 : scroller.getBoundingClientRect().top;
      const positions = slugs.flatMap((slug) => {
        const element = headingIn(root, slug);
        return element === null ? [] : [{ slug, top: element.getBoundingClientRect().top - origin }];
      });
      setActive(activeSlug(positions, atBottom(scroller, root)));
    };
    measure();
    const target: HTMLElement | Window = scroller ?? window;
    target.addEventListener('scroll', measure, { passive: true });
    return () => {
      target.removeEventListener('scroll', measure);
    };
  }, [container, slugs]);
  return [active, setActive] as const;
}
