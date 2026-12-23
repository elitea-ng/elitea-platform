import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, within } from 'storybook/test';

import { lineDiff } from '@/shared/lib/lineDiff';

import { DiffView } from '.';

const before = 'graph TD\n  Client --> Gateway\n  Gateway --> Orders';
const after = 'graph TD\n  Client --> Gateway\n  Gateway --> Billing\n  Billing --> Orders';

const meta = {
  title: 'shared/ui/DiffView',
  component: DiffView,
  parameters: { a11y: { test: 'error' } },
  args: { parts: lineDiff(before, after), 'data-testid': 'diff' },
} satisfies Meta<typeof DiffView>;

export default meta;
type Story = StoryObj<typeof meta>;

const linesOf = (diff: HTMLElement) =>
  [...diff.querySelectorAll<HTMLElement>('[data-diff-kind]')].map((line) => line.textContent);

/** A sign starts each changed line, so the colour is not the only mark. The old text comes before the new text. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const diff = within(canvasElement).getByTestId('diff');
    await expect(linesOf(diff)).toEqual([
      '  graph TD',
      '    Client --> Gateway',
      '-   Gateway --> Orders',
      '+   Gateway --> Billing',
      '+   Billing --> Orders',
    ]);
    const groundOf = (kind: string) =>
      getComputedStyle(diff.querySelector(`[data-diff-kind="${kind}"]`) ?? diff).backgroundColor;
    await expect(new Set(['unchanged', 'removed', 'added'].map(groundOf)).size).toBe(3);
  },
};

export const NoChanges: Story = {
  args: { parts: lineDiff(before, before) },
  play: async ({ canvasElement }) => {
    const diff = within(canvasElement).getByTestId('diff');
    await expect(linesOf(diff)).toHaveLength(3);
    await expect(diff.querySelectorAll('[data-diff-kind="unchanged"]')).toHaveLength(3);
  },
};

/** A new document: there is no old text. */
export const OnlyAdded: Story = {
  args: { parts: lineDiff('', after) },
  play: async ({ canvasElement }) => {
    const diff = within(canvasElement).getByTestId('diff');
    await expect(linesOf(diff)).toHaveLength(4);
    await expect(diff.querySelectorAll('[data-diff-kind="added"]')).toHaveLength(4);
  },
};

/** A long line does not wrap: the block scrolls, the page does not become wider, and the keyboard can scroll the block. */
export const LongLine: Story = {
  args: { parts: lineDiff('', `Client --> ${'Gateway --> '.repeat(30)}Orders`) },
  play: async ({ canvasElement }) => {
    const diff = within(canvasElement).getByTestId('diff');
    await expect(diff.scrollWidth).toBeGreaterThan(diff.clientWidth);
    await userEvent.tab();
    await expect(within(canvasElement).getByRole('region', { name: 'Changes' })).toHaveFocus();
    const page = canvasElement.ownerDocument.documentElement;
    await expect(page.scrollWidth).toBe(page.clientWidth);
  },
};
