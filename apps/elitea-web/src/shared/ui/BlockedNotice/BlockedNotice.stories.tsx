import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { BlockedNotice } from '.';

const meta = {
  title: 'shared/ui/BlockedNotice',
  component: BlockedNotice,
  parameters: { a11y: { test: 'error' } },
  args: {
    notice: { kind: 'guardrail', stage: 'input', reference: '3f2a9c4e8b1d6a7f0e5c2b9d4a8f1e6c', reported: true },
  },
} satisfies Meta<typeof BlockedNotice>;

export default meta;
type Story = StoryObj<typeof meta>;

export const GuardrailInput: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByTestId('blocked-notice-copy')).toBeEnabled();
  },
};

export const RateLimited: Story = {
  args: { notice: { kind: 'rate_limited', reference: '5e6f708192a3b4c5d6e7f8091a2b3c4d', retryAfter: 30, reported: false } },
};

export const BudgetWithControlName: Story = {
  args: { notice: { kind: 'budget_exceeded', policy: 'Monthly team budget', reference: '6f708192a3b4c5d6e7f8091a2b3c4d5e', reported: false } },
};

export const WithoutReference: Story = {
  args: { notice: { kind: 'approval_rejected', reported: false } },
};
