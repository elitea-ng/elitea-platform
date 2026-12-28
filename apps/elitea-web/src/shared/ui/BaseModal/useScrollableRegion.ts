import { useCallback, useEffect, useState, type RefCallback } from 'react';

const REGION = 'region';

/**
 * A region that scrolls must be reachable by keyboard, or a person who cannot
 * use a mouse cannot read what is below the fold. The content of a dialog
 * scrolls only when it is taller than the window, so it takes a tab stop only
 * then: a dialog that fits gets no extra stop.
 */
export function useScrollableRegion(titleId: string): { readonly ref: RefCallback<HTMLElement>; readonly props: Record<string, string | number> } {
  const [node, setNode] = useState<HTMLElement | null>(null);
  const [scrollable, setScrollable] = useState(false);
  const ref = useCallback((element: HTMLElement | null) => setNode(element), []);

  useEffect(() => {
    if (node === null) return undefined;
    const measure = (): void => setScrollable(node.scrollHeight > node.clientHeight + 1);
    measure();
    if (typeof ResizeObserver === 'undefined') return undefined;
    const observer = new ResizeObserver(measure);
    observer.observe(node);
    for (const child of Array.from(node.children)) observer.observe(child);
    return () => observer.disconnect();
  }, [node]);

  return { ref, props: scrollable ? { tabIndex: 0, role: REGION, 'aria-labelledby': titleId } : {} };
}
