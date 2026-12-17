import { describe, expect, it } from 'vitest';

import {
  clampScale,
  clampView,
  fitView,
  IDENTITY_VIEW,
  keyAction,
  MAX_SCALE,
  MIN_SCALE,
  PAN_STEP,
  panBy,
  wheelZoom,
  ZOOM_STEP,
  zoomAt,
  zoomStep,
} from './viewportMath';

const NO_KEYS = { ctrlKey: false, metaKey: false, altKey: false };

describe('zoom clamping (issue 3987)', () => {
  it('keeps the scale between 0.25× and 4×', () => {
    expect(clampScale(0.01)).toBe(MIN_SCALE);
    expect(clampScale(10)).toBe(MAX_SCALE);
    expect(clampScale(2)).toBe(2);
    expect(clampScale(Number.NaN)).toBe(1);
  });

  it('does not drift when a zoom past the limit changes nothing', () => {
    const atMax = { scale: MAX_SCALE, x: 12, y: 7 };
    expect(zoomAt(atMax, MAX_SCALE * ZOOM_STEP, { x: 100, y: 100 })).toBe(atMax);
  });

  it('steps by 1.2× around the viewport centre and stops at the limits', () => {
    const viewport = { width: 200, height: 100 };
    const once = zoomStep(IDENTITY_VIEW, 1, viewport);
    expect(once.scale).toBeCloseTo(1.2);
    // The centre stays put: (100 - x) / scale is the same content point.
    expect((100 - once.x) / once.scale).toBeCloseTo(100);
    let view = IDENTITY_VIEW;
    for (let i = 0; i < 30; i += 1) view = zoomStep(view, -1, viewport);
    expect(view.scale).toBe(MIN_SCALE);
  });
});

describe('zoom around a point', () => {
  it('keeps the content under the pointer where it was', () => {
    const view = { scale: 1.5, x: -20, y: 10 };
    const anchor = { x: 80, y: 40 };
    const before = { x: (anchor.x - view.x) / view.scale, y: (anchor.y - view.y) / view.scale };
    const next = zoomAt(view, 3, anchor);
    expect((anchor.x - next.x) / next.scale).toBeCloseTo(before.x);
    expect((anchor.y - next.y) / next.scale).toBeCloseTo(before.y);
  });
});

describe('fit calculation', () => {
  it('scales the whole content into the viewport, centred', () => {
    // 800×400 into 400×400: width decides, 0.5×, centred vertically.
    expect(fitView({ width: 800, height: 400 }, { width: 400, height: 400 })).toEqual({ scale: 0.5, x: 0, y: 100 });
  });

  it('is 1× for content that already fills the viewport', () => {
    expect(fitView({ width: 300, height: 120 }, { width: 300, height: 120 })).toEqual({ scale: 1, x: 0, y: 0 });
  });

  it('clamps a tiny or huge content to the zoom range', () => {
    expect(fitView({ width: 10, height: 10 }, { width: 1000, height: 1000 }).scale).toBe(MAX_SCALE);
    expect(fitView({ width: 100_000, height: 10 }, { width: 100, height: 100 }).scale).toBe(MIN_SCALE);
  });

  it('gives the identity view before anything is laid out', () => {
    expect(fitView({ width: 0, height: 0 }, { width: 100, height: 100 })).toBe(IDENTITY_VIEW);
    expect(fitView({ width: 100, height: 100 }, { width: 0, height: 50 })).toBe(IDENTITY_VIEW);
  });
});

describe('key handling', () => {
  it('maps + - 0 f and the arrows', () => {
    expect(keyAction({ key: '+', ...NO_KEYS })).toEqual({ kind: 'zoom', direction: 1 });
    expect(keyAction({ key: '=', ...NO_KEYS })).toEqual({ kind: 'zoom', direction: 1 });
    expect(keyAction({ key: '-', ...NO_KEYS })).toEqual({ kind: 'zoom', direction: -1 });
    expect(keyAction({ key: '0', ...NO_KEYS })).toEqual({ kind: 'fit' });
    expect(keyAction({ key: 'f', ...NO_KEYS })).toEqual({ kind: 'fullscreen' });
    expect(keyAction({ key: 'ArrowLeft', ...NO_KEYS })).toEqual({ kind: 'pan', dx: PAN_STEP, dy: 0 });
    expect(keyAction({ key: 'ArrowDown', ...NO_KEYS })).toEqual({ kind: 'pan', dx: 0, dy: -PAN_STEP });
  });

  it('leaves other keys and every modified key to the browser', () => {
    expect(keyAction({ key: 'a', ...NO_KEYS })).toBeNull();
    expect(keyAction({ key: '+', ...NO_KEYS, ctrlKey: true })).toBeNull();
    expect(keyAction({ key: '0', ...NO_KEYS, metaKey: true })).toBeNull();
    expect(keyAction({ key: 'f', ...NO_KEYS, altKey: true })).toBeNull();
  });

  it('pans by a delta', () => {
    expect(panBy({ scale: 2, x: 1, y: 2 }, 10, -5)).toEqual({ scale: 2, x: 11, y: -3 });
  });
});

describe('pan bounds', () => {
  const content = { width: 100, height: 50 };
  const viewport = { width: 100, height: 50 };

  it('keeps zoomed-in content covering the viewport', () => {
    expect(clampView({ scale: 2, x: 500, y: -500 }, content, viewport)).toEqual({ scale: 2, x: 0, y: -50 });
  });

  it('keeps zoomed-out content inside the viewport', () => {
    expect(clampView({ scale: 0.5, x: -20, y: 80 }, content, viewport)).toEqual({ scale: 0.5, x: 0, y: 25 });
  });

  it('leaves a view in bounds, or one not laid out, alone', () => {
    const inside = { scale: 2, x: -10, y: -10 };
    expect(clampView(inside, content, viewport)).toBe(inside);
    expect(clampView({ scale: 2, x: 999, y: 0 }, { width: 0, height: 0 }, viewport)).toEqual({ scale: 2, x: 999, y: 0 });
  });
});

describe('wheel with and without a modifier', () => {
  const anchor = { x: 50, y: 50 };

  it('a plain wheel is the page scroll: no zoom', () => {
    expect(wheelZoom(IDENTITY_VIEW, { deltaY: -100, ctrlKey: false, metaKey: false }, anchor)).toBeNull();
  });

  it('a trackpad pinch zooms by its delta, not one step per event', () => {
    let view = IDENTITY_VIEW;
    for (let i = 0; i < 20; i += 1) view = wheelZoom(view, { deltaY: -2, ctrlKey: true, metaKey: false }, anchor) ?? view;
    // 20 events of 2px: about 1.08×, not 1.2^20.
    expect(view.scale).toBeGreaterThan(1);
    expect(view.scale).toBeLessThan(1.2);
    // A line-mode notch is capped at one step.
    expect(wheelZoom(IDENTITY_VIEW, { deltaY: -10, deltaMode: 1, ctrlKey: true, metaKey: false }, anchor)?.scale).toBeCloseTo(1.2);
  });

  it('Ctrl or ⌘ + wheel up zooms in, down zooms out', () => {
    expect(wheelZoom(IDENTITY_VIEW, { deltaY: -100, ctrlKey: true, metaKey: false }, anchor)?.scale).toBeCloseTo(1.2);
    expect(wheelZoom(IDENTITY_VIEW, { deltaY: 100, ctrlKey: false, metaKey: true }, anchor)?.scale).toBeCloseTo(1 / 1.2);
    expect(wheelZoom(IDENTITY_VIEW, { deltaY: 0, ctrlKey: true, metaKey: false }, anchor)).toBe(IDENTITY_VIEW);
  });
});
