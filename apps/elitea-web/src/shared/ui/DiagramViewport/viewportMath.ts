/**
 * The arithmetic of a zoomable, pannable diagram (issue 3987), kept apart from
 * React so every rule is a plain function with its own test.
 *
 * A view is `{scale, x, y}`: the content is drawn with
 * `transform: translate(x, y) scale(scale)` from its top-left corner. Zooming
 * "around a point" keeps the content under that point where it is, which is
 * what makes Ctrl/⌘ + wheel feel anchored to the pointer.
 */

export interface ViewState {
  readonly scale: number;
  readonly x: number;
  readonly y: number;
}

export interface Size {
  readonly width: number;
  readonly height: number;
}

export const MIN_SCALE = 0.25;
export const MAX_SCALE = 4;
/** One step of − / + (and of one wheel notch). */
export const ZOOM_STEP = 1.2;
/** How far an arrow key moves the content, in CSS pixels. */
export const PAN_STEP = 48;

export const IDENTITY_VIEW: ViewState = { scale: 1, x: 0, y: 0 };

export function clampScale(scale: number): number {
  if (!Number.isFinite(scale)) return 1;
  return Math.min(MAX_SCALE, Math.max(MIN_SCALE, scale));
}

/**
 * Scale to `next` keeping the content point under `anchor` (viewport
 * coordinates) in place. A clamped zoom that does not change the scale
 * returns the view unchanged, so a zoom past a limit does not drift.
 */
export function zoomAt(view: ViewState, next: number, anchor: { x: number; y: number }): ViewState {
  const scale = clampScale(next);
  if (scale === view.scale) return view;
  const ratio = scale / view.scale;
  return {
    scale,
    x: anchor.x - (anchor.x - view.x) * ratio,
    y: anchor.y - (anchor.y - view.y) * ratio,
  };
}

/** One step in or out, around the viewport's centre. */
export function zoomStep(view: ViewState, direction: 1 | -1, viewport: Size): ViewState {
  const factor = direction === 1 ? ZOOM_STEP : 1 / ZOOM_STEP;
  return zoomAt(view, view.scale * factor, { x: viewport.width / 2, y: viewport.height / 2 });
}

/**
 * The view that shows the whole content, centred. The content's size is its
 * UNSCALED size. Zero sizes (not laid out yet) give the identity view.
 */
export function fitView(content: Size, viewport: Size): ViewState {
  if (content.width <= 0 || content.height <= 0 || viewport.width <= 0 || viewport.height <= 0) {
    return IDENTITY_VIEW;
  }
  const scale = clampScale(Math.min(viewport.width / content.width, viewport.height / content.height));
  return {
    scale,
    x: (viewport.width - content.width * scale) / 2,
    y: (viewport.height - content.height * scale) / 2,
  };
}

export function panBy(view: ViewState, dx: number, dy: number): ViewState {
  return { ...view, x: view.x + dx, y: view.y + dy };
}

/** What a key does while the viewport has focus; null for a key it leaves alone. */
export type ViewportKeyAction =
  | { readonly kind: 'zoom'; readonly direction: 1 | -1 }
  | { readonly kind: 'fit' }
  | { readonly kind: 'fullscreen' }
  | { readonly kind: 'pan'; readonly dx: number; readonly dy: number };

const PAN_KEYS: Readonly<Record<string, readonly [number, number]>> = {
  ArrowLeft: [PAN_STEP, 0],
  ArrowRight: [-PAN_STEP, 0],
  ArrowUp: [0, PAN_STEP],
  ArrowDown: [0, -PAN_STEP],
};

/**
 * `+`/`=` zoom in, `-` zoom out, `0` fit, `f` fullscreen, arrows pan (the
 * content moves the way the arrow points you LOOK, as in a map). A key with
 * Ctrl, ⌘ or Alt is the browser's, never the viewport's.
 */
export function keyAction(event: {
  readonly key: string;
  readonly ctrlKey: boolean;
  readonly metaKey: boolean;
  readonly altKey: boolean;
}): ViewportKeyAction | null {
  if (event.ctrlKey || event.metaKey || event.altKey) return null;
  if (event.key === '+' || event.key === '=') return { kind: 'zoom', direction: 1 };
  if (event.key === '-' || event.key === '_') return { kind: 'zoom', direction: -1 };
  if (event.key === '0') return { kind: 'fit' };
  if (event.key === 'f' || event.key === 'F') return { kind: 'fullscreen' };
  const pan = PAN_KEYS[event.key];
  return pan === undefined ? null : { kind: 'pan', dx: pan[0], dy: pan[1] };
}

/** Pixels per wheel line and per wheel page, for `deltaMode` 1 and 2. */
const LINE_PX = 16;
const PAGE_PX = 800;
/** Zoom per pixel of wheel delta: a mouse notch (~100px) is about one 1.2× step. */
const WHEEL_RATE = 0.002;

/**
 * A wheel event zooms only with Ctrl or ⌘ held (a trackpad pinch arrives as
 * Ctrl + wheel too). Without one it is the page's scroll, and null.
 *
 * PROPORTIONAL TO THE DELTA, capped at one step. A pinch sends dozens of
 * small-delta events per gesture; a fixed step per event would race to a
 * limit in a fraction of a second. A mouse notch is still one 1.2× step.
 */
export function wheelZoom(
  view: ViewState,
  event: { readonly deltaY: number; readonly deltaMode?: number; readonly ctrlKey: boolean; readonly metaKey: boolean },
  anchor: { x: number; y: number },
): ViewState | null {
  if (!event.ctrlKey && !event.metaKey) return null;
  if (event.deltaY === 0) return view;
  const unit = event.deltaMode === 1 ? LINE_PX : event.deltaMode === 2 ? PAGE_PX : 1;
  const factor = Math.min(ZOOM_STEP, Math.max(1 / ZOOM_STEP, Math.exp(-event.deltaY * unit * WHEEL_RATE)));
  return zoomAt(view, view.scale * factor, anchor);
}

/**
 * Keep the content reachable: content larger than the viewport always covers
 * it (no blank frame after a long drag), content smaller stays inside it.
 * Sizes of zero (not laid out) leave the view as it is.
 */
export function clampView(view: ViewState, content: Size, viewport: Size): ViewState {
  if (content.width <= 0 || content.height <= 0 || viewport.width <= 0 || viewport.height <= 0) return view;
  const bound = (offset: number, room: number) => Math.min(Math.max(offset, Math.min(0, room)), Math.max(0, room));
  const x = bound(view.x, viewport.width - content.width * view.scale);
  const y = bound(view.y, viewport.height - content.height * view.scale);
  return x === view.x && y === view.y ? view : { ...view, x, y };
}
