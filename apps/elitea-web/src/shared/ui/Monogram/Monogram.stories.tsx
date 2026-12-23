import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { Monogram } from '.';

const meta = {
  title: 'shared/ui/Monogram',
  component: Monogram,
  parameters: { a11y: { test: 'error' } },
  args: { name: 'Research helper', size: '2.5rem' },
} satisfies Meta<typeof Monogram>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Decoration: the name stands next to it, so a screen reader skips the initials. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const monogram = within(canvasElement).getByTestId('monogram');
    await expect(monogram).toHaveTextContent('RH');
    await expect(monogram).toHaveAttribute('aria-hidden', 'true');
    const style = getComputedStyle(monogram);
    await expect(style.width).toBe('40px');
    await expect(style.height).toBe('40px');
  },
};

/** The size of a row in a list. */
export const Small: Story = {
  args: { size: '2rem', variant: 'labelSmall' },
  play: async ({ canvasElement }) => {
    await expect(getComputedStyle(within(canvasElement).getByTestId('monogram')).width).toBe('32px');
  },
};

export const OneWordName: Story = {
  args: { name: 'Translator' },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByTestId('monogram').textContent).toBe('T');
  },
};
