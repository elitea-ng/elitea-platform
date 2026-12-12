import { getViewportForBounds } from '@xyflow/react';
import { afterEach, expect, it, vi } from 'vitest';

import { CANVAS_CONTROLS_TEST_ID, FLOW_EDITOR_DEFAULT_FIT, flowEditorFitViewOptions } from './flowEditorFitView';

const graphBounds = { x: 60, y: 200, width: 473, height: 1467 };

/** xyflow 12's `padding: 0.1` in pixels: what the editor's fit has always been. */
function legacyPadding(width: number, height = 573) {
  const side = (size: number) => `${Math.floor((size - size / 1.1) / 2)}px` as const;
  return { x: side(width), y: side(height) };
}

function canvas(width: number, controlWidth = 28) {
  const element = document.createElement('div');
  const controls = document.createElement('div');
  controls.dataset.testid = CANVAS_CONTROLS_TEST_ID;
  element.append(controls);
  vi.spyOn(element, 'getBoundingClientRect').mockReturnValue(new DOMRect(616, 133, width, 573));
  vi.spyOn(controls, 'getBoundingClientRect').mockReturnValue(new DOMRect(628, 531, controlWidth, 170));
  return element;
}

afterEach(() => vi.restoreAllMocks());

it('fits restored graph bounds to the right of the fixed controls in a narrow shell canvas', () => {
  const width = 161;
  const options = flowEditorFitViewOptions(canvas(width));
  const ordinary = getViewportForBounds(graphBounds, width, 573, 0.1, 2, legacyPadding(width));
  const fitted = getViewportForBounds(graphBounds, width, 573, 0.1, 2, options.padding);
  const controlRight = 40;
  expect(ordinary.x + graphBounds.x * ordinary.zoom).toBeLessThan(controlRight);
  expect(fitted.x + graphBounds.x * fitted.zoom).toBeGreaterThan(controlRight);
  expect(fitted.x + (graphBounds.x + graphBounds.width) * fitted.zoom).toBeLessThan(width);
  expect(fitted.y + graphBounds.y * fitted.zoom).toBeGreaterThan(0);
  expect(fitted.y + (graphBounds.y + graphBounds.height) * fitted.zoom).toBeLessThan(573);
});

it('preserves the default fit when its existing padding already clears the controls', () => {
  const width = 1200;
  const options = flowEditorFitViewOptions(canvas(width));
  expect(getViewportForBounds(graphBounds, width, 573, 0.1, 2, options.padding))
    .toEqual(getViewportForBounds(graphBounds, width, 573, 0.1, 2, legacyPadding(width)));
});

it('measures a wider control column instead of assuming a fixed button width', () => {
  const width = 240;
  const options = flowEditorFitViewOptions(canvas(width, 60));
  const fitted = getViewportForBounds(graphBounds, width, 573, 0.1, 2, options.padding);
  expect(fitted.x + graphBounds.x * fitted.zoom).toBeGreaterThan(72);
});

it('keeps the legacy fit when the canvas or controls are not measured', () => {
  expect(flowEditorFitViewOptions(null)).toBe(FLOW_EDITOR_DEFAULT_FIT);
  expect(flowEditorFitViewOptions(document.createElement('div'))).toBe(FLOW_EDITOR_DEFAULT_FIT);
  expect(flowEditorFitViewOptions(canvas(0))).toBe(FLOW_EDITOR_DEFAULT_FIT);
  expect(flowEditorFitViewOptions(canvas(161, 0))).toBe(FLOW_EDITOR_DEFAULT_FIT);
});

it('spells the unmeasured fit as the same per-side share as xyflow 12 padding 0.1', () => {
  for (const [width, height] of [[1200, 573], [161, 573], [800, 900]] as const) {
    expect(getViewportForBounds(graphBounds, width, height, 0.1, 2, FLOW_EDITOR_DEFAULT_FIT.padding).zoom)
      .toBeCloseTo(getViewportForBounds(graphBounds, width, height, 0.1, 2, legacyPadding(width, height)).zoom, 2);
  }
});
