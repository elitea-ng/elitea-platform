import type { FitViewOptions } from '@xyflow/react';

/**
 * The fit the editor has always used: xyflow 12's `padding: 0.1`, which it
 * resolved per side as `(size - size / 1.1) / 2` pixels. xyflow 13 reads a
 * bare number as pixels, so the same fit is spelled out in pixels here.
 */
const DEFAULT_PADDING = 0.1;
const CONTROL_GAP = 12;

function defaultSidePadding(size: number): number {
  return Math.floor((size - size / (1 + DEFAULT_PADDING)) / 2);
}

export function flowEditorFitViewOptions(canvas: HTMLElement | null): FitViewOptions | undefined {
  const controls = canvas?.querySelector<HTMLElement>('.react-flow__controls');
  if (!canvas || !controls) return undefined;
  const canvasBounds = canvas.getBoundingClientRect();
  const controlsBounds = controls.getBoundingClientRect();
  if (canvasBounds.width <= 0 || controlsBounds.width <= 0) return undefined;
  const x = defaultSidePadding(canvasBounds.width);
  const y = defaultSidePadding(canvasBounds.height);
  const left = Math.max(x, controlsBounds.right - canvasBounds.left + CONTROL_GAP);
  return { padding: { x: `${x}px`, y: `${y}px`, left: `${left}px` } };
}
