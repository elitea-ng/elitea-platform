/**
 * The state and the input handling of one diagram viewport (issue 3987).
 *
 * THE WHEEL LISTENER IS NATIVE. React attaches `wheel` as a passive listener,
 * and a passive listener cannot `preventDefault`: Ctrl + wheel would zoom the
 * diagram AND the browser page. So the listener is added on the element with
 * `{passive: false}`, and it cancels the event only when it zooms — a plain
 * wheel keeps scrolling the page.
 */
import { useCallback, useEffect, useRef, useState } from 'react';

import {
  clampView,
  fitView,
  IDENTITY_VIEW,
  keyAction,
  panBy,
  wheelZoom,
  zoomStep,
  type Size,
  type ViewState,
} from './viewportMath';

interface DragStart {
  readonly pointerId: number;
  readonly x: number;
  readonly y: number;
  readonly view: ViewState;
}

function sizeOf(element: HTMLElement | null): Size {
  if (element === null) return { width: 0, height: 0 };
  return { width: element.clientWidth, height: element.clientHeight };
}

/** The content's own size, without the transform (offset sizes ignore transforms). */
function contentSizeOf(element: HTMLElement | null): Size {
  if (element === null) return { width: 0, height: 0 };
  return { width: element.offsetWidth, height: element.offsetHeight };
}

export interface DiagramViewportControls {
  readonly view: ViewState;
  readonly viewportRef: React.RefObject<HTMLDivElement | null>;
  readonly contentRef: React.RefObject<HTMLDivElement | null>;
  readonly dragging: boolean;
  readonly zoomIn: () => void;
  readonly zoomOut: () => void;
  readonly fit: () => void;
  readonly onKeyDown: (event: React.KeyboardEvent<HTMLElement>) => void;
  readonly onPointerDown: (event: React.PointerEvent<HTMLElement>) => void;
  readonly onPointerMove: (event: React.PointerEvent<HTMLElement>) => void;
  readonly onPointerUp: (event: React.PointerEvent<HTMLElement>) => void;
}

/**
 * `onFullscreen`: what `f` does; without it the key is left alone.
 * `autoFit`: the view fits the diagram when it opens, and again while the diagram changes its size
 * (a diagram that is drawn after the frame is), until the reader has moved it.
 */
export function useDiagramViewport(onFullscreen?: () => void, autoFit = false): DiagramViewportControls {
  const viewportRef = useRef<HTMLDivElement | null>(null);
  const contentRef = useRef<HTMLDivElement | null>(null);
  const [view, setRawView] = useState<ViewState>(IDENTITY_VIEW);
  const [drag, setDrag] = useState<DragStart | null>(null);
  /** Set once the reader has moved the view: from then on it is no longer fitted by itself. */
  const moved = useRef(false);
  // Every move is clamped, so neither a drag nor the arrows lose the diagram.
  const setView = useCallback((next: ViewState | ((current: ViewState) => ViewState)) => {
    moved.current = true;
    setRawView((current) => {
      const target = typeof next === 'function' ? next(current) : next;
      return clampView(target, contentSizeOf(contentRef.current), sizeOf(viewportRef.current));
    });
  }, []);

  const zoomIn = useCallback(() => {
    setView((current) => zoomStep(current, 1, sizeOf(viewportRef.current)));
  }, [setView]);
  const zoomOut = useCallback(() => {
    setView((current) => zoomStep(current, -1, sizeOf(viewportRef.current)));
  }, [setView]);
  // Fit is also the reset: inline, where the content already fills the
  // column, the fitted view is 1×.
  const fit = useCallback(() => {
    setView(fitView(contentSizeOf(contentRef.current), sizeOf(viewportRef.current)));
  }, [setView]);

  useEffect(() => {
    const content = contentRef.current;
    if (!autoFit || content === null) return;
    const fitUnlessMoved = (): void => {
      if (!moved.current) {
        fit();
        moved.current = false;
      }
    };
    const frame = requestAnimationFrame(fitUnlessMoved);
    const observer = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(fitUnlessMoved);
    observer?.observe(content);
    const viewport = viewportRef.current;
    if (viewport !== null) observer?.observe(viewport);
    return () => {
      cancelAnimationFrame(frame);
      observer?.disconnect();
    };
  }, [autoFit, fit]);

  useEffect(() => {
    const element = viewportRef.current;
    if (element === null) return;
    const onWheel = (event: WheelEvent) => {
      // No modifier: the page's scroll, untouched.
      if (!event.ctrlKey && !event.metaKey) return;
      // With one, the browser's own page zoom is cancelled even at a limit.
      event.preventDefault();
      const rect = element.getBoundingClientRect();
      const anchor = { x: event.clientX - rect.left, y: event.clientY - rect.top };
      setView((current) => wheelZoom(current, event, anchor) ?? current);
    };
    element.addEventListener('wheel', onWheel, { passive: false });
    return () => {
      element.removeEventListener('wheel', onWheel);
    };
  }, [setView]);

  const onKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLElement>) => {
      const action = keyAction(event);
      if (action === null) return;
      if (action.kind === 'fullscreen' && onFullscreen === undefined) return;
      event.preventDefault();
      if (action.kind === 'zoom') setView((current) => zoomStep(current, action.direction, sizeOf(viewportRef.current)));
      else if (action.kind === 'fit') fit();
      else if (action.kind === 'pan') setView((current) => panBy(current, action.dx, action.dy));
      else onFullscreen?.();
    },
    [fit, onFullscreen, setView],
  );

  const onPointerDown = useCallback(
    (event: React.PointerEvent<HTMLElement>) => {
      // Drag pans only once zoomed in: at 1× a drag is a text selection.
      if (event.button !== 0 || view.scale <= 1) return;
      event.currentTarget.setPointerCapture?.(event.pointerId);
      setDrag({ pointerId: event.pointerId, x: event.clientX, y: event.clientY, view });
    },
    [view],
  );
  const onPointerMove = useCallback(
    (event: React.PointerEvent<HTMLElement>) => {
      if (drag?.pointerId !== event.pointerId) return;
      setView(panBy(drag.view, event.clientX - drag.x, event.clientY - drag.y));
    },
    [drag, setView],
  );
  const onPointerUp = useCallback(
    (event: React.PointerEvent<HTMLElement>) => {
      if (drag?.pointerId !== event.pointerId) return;
      event.currentTarget.releasePointerCapture?.(event.pointerId);
      setDrag(null);
    },
    [drag],
  );

  return {
    view,
    viewportRef,
    contentRef,
    dragging: drag !== null,
    zoomIn,
    zoomOut,
    fit,
    onKeyDown,
    onPointerDown,
    onPointerMove,
    onPointerUp,
  };
}
