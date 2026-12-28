import { expect, waitFor } from 'storybook/test';

import { cellSelector } from './Page';

const PAINT = [
  'color',
  'background-color',
  'border-block-end-color',
  'border-block-end-width',
  'border-block-start-color',
  'outline-style',
  'box-shadow',
  'opacity',
  'text-decoration-line',
  'transform',
] as const;

const paintOf = (element: Element, pseudo?: string): string => {
  const style = getComputedStyle(element, pseudo);
  return PAINT.map((property) => style.getPropertyValue(property)).join(' ');
};

/** The cell of a state grid in the light half, which comes first. */
export function cellOf(canvasElement: HTMLElement, row: string, state: string): HTMLElement {
  const cell = canvasElement.querySelector<HTMLElement>(cellSelector(row, state));
  if (!cell) throw new Error(`no cell ${row}, ${state}`);
  return cell;
}

/** What a state can change in a cell: the paint of each element and of the lines drawn before and after it. */
export function lookOf(canvasElement: HTMLElement, row: string, state: string): string {
  return Array.from(cellOf(canvasElement, row, state).querySelectorAll('*'))
    .flatMap((element) => [paintOf(element), paintOf(element, '::before'), paintOf(element, '::after')])
    .join('\n');
}

/** Nothing in the cell is on its way to its place or its colour; a loader never ends, so it does not count. */
const isAtRest = (cell: HTMLElement): boolean =>
  cell
    .getAnimations({ subtree: true })
    .every(
      (animation) => animation.playState !== 'running' || animation.effect?.getComputedTiming().endTime === Infinity,
    );

/** Each state of the row has a look of its own: it differs from the default when both are at rest. */
export async function expectDrawn(canvasElement: HTMLElement, row: string, states: readonly string[]): Promise<void> {
  for (const state of states) {
    await waitFor(async () => {
      for (const name of [state, 'default']) {
        await expect(isAtRest(cellOf(canvasElement, row, name)), `${row}, ${name}, at rest`).toBe(true);
      }
      await expect(lookOf(canvasElement, row, state), `${row}, ${state}`).not.toBe(
        lookOf(canvasElement, row, 'default'),
      );
    });
  }
}
