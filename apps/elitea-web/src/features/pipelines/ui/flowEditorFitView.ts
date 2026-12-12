import type { FitViewOptions } from '@xyflow/react';

/**
 * The fit the editor has always used: xyflow 12's `padding: 0.1`, which it
 * resolved per side as `(size - size / 1.1) / 2` pixels. xyflow 13 reads a
 * bare number as pixels and falls back to '5%' when no padding is given, so
 * every fit the editor makes (the initial fit, the canvas Fit button, the
 * imperative `fitView()`) passes these options.
 */
const DEFAULT_PADDING = 0.1;
/**
 * The editor's own control strip (`CanvasControls`). It replaced xyflow's
 * `<Controls>`, so `.react-flow__controls` no longer exists and the fit never
 * cleared the strip; both sides now share this test id.
 */
export const CANVAS_CONTROLS_TEST_ID = 'pipeline-canvas-controls';
const CONTROL_GAP = 12;
/** The same fit as a share of the canvas, for a canvas not measured yet. */
const DEFAULT_SIDE_PERCENT = `${((1 - 1 / (1 + DEFAULT_PADDING)) / 2) * 100}%` as const;

function defaultSidePadding(size: number): number {
  return Math.floor((size - size / (1 + DEFAULT_PADDING)) / 2);
}

/** The editor's fit when nothing can be measured: xyflow 12's 0.1, per side. */
export const FLOW_EDITOR_DEFAULT_FIT: FitViewOptions = { padding: DEFAULT_SIDE_PERCENT };

export function flowEditorFitViewOptions(canvas: HTMLElement | null): FitViewOptions {
  const controls = canvas?.querySelector<HTMLElement>(`[data-testid="${CANVAS_CONTROLS_TEST_ID}"]`);
  if (!canvas || !controls) return FLOW_EDITOR_DEFAULT_FIT;
  const canvasBounds = canvas.getBoundingClientRect();
  const controlsBounds = controls.getBoundingClientRect();
  if (canvasBounds.width <= 0 || controlsBounds.width <= 0) return FLOW_EDITOR_DEFAULT_FIT;
  const x = defaultSidePadding(canvasBounds.width);
  const y = defaultSidePadding(canvasBounds.height);
  const left = Math.max(x, controlsBounds.right - canvasBounds.left + CONTROL_GAP);
  return { padding: { x: `${x}px`, y: `${y}px`, left: `${left}px` } };
}
