import { useState } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { ContextBudgetModeControl } from '.';

const meta = {
  title: 'shared/ui/ContextBudgetModeControl',
  component: ContextBudgetModeControl,
  parameters: { a11y: { test: 'error' } },
  args: { value: 'balanced', onChange: fn() },
  // The page that owns the setting keeps the choice.
  render: function Setting({ value: initial, onChange, ...rest }) {
    const [value, setValue] = useState(initial);
    return (
      <ContextBudgetModeControl
        {...rest}
        value={value}
        onChange={(next) => {
          setValue(next);
          onChange(next);
        }}
      />
    );
  },
} satisfies Meta<typeof ContextBudgetModeControl>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvasElement }) => {
    const group = within(within(canvasElement).getByRole('radiogroup', { name: 'Context window' }));
    await expect(group.getByRole('radio', { name: /^Balanced/ })).toBeChecked();
    await expect(group.getByRole('radio', { name: /^Full/ })).not.toBeChecked();
    await expect(within(canvasElement).getByText(/compaction starts at 90%/)).toBeVisible();
  },
};

/** Tab goes to the choice in force, the arrow key changes it. */
export const ChoosesByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await userEvent.tab();
    await expect(canvas.getByRole('radio', { name: /^Balanced/ })).toHaveFocus();
    await userEvent.keyboard('{ArrowRight}');
    await expect(args.onChange).toHaveBeenCalledWith('full');
    await waitFor(() => expect(canvas.getByRole('radio', { name: /^Full/ })).toBeChecked());
  },
};

/** The change is being saved. */
export const Disabled: Story = {
  args: { value: 'full', disabled: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('radio', { name: /^Balanced/ })).toBeDisabled();
    await expect(canvas.getByRole('radio', { name: /^Full/ })).toBeDisabled();
    await expect(canvas.getByRole('radio', { name: /^Full/ })).toBeChecked();
  },
};
