import { type ComponentProps, useState } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { PublishingTerms } from '.';

/** The dialog that owns the terms keeps the answer. */
function Dialog({ agreed: initial, onAgreedChange, ...rest }: ComponentProps<typeof PublishingTerms>) {
  const [agreed, setAgreed] = useState(initial);
  return (
    <PublishingTerms
      {...rest}
      agreed={agreed}
      onAgreedChange={(next) => {
        setAgreed(next);
        onAgreedChange(next);
      }}
    />
  );
}

const meta = {
  title: 'shared/ui/PublishingTerms',
  component: PublishingTerms,
  parameters: { a11y: { test: 'error' } },
  args: { kind: 'agent', agreed: false, onAgreedChange: fn() },
  // A new value from the controls starts the owner again.
  render: (args) => <Dialog key={String(args.agreed)} {...args} />,
  decorators: [
    (Story) => (
      <Box sx={{ maxWidth: '30rem' }}>
        <Story />
      </Box>
    ),
  ],
} satisfies Meta<typeof PublishingTerms>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Agent: Story = {
  play: async ({ canvasElement }) => {
    const terms = within(within(canvasElement).getByRole('region', { name: 'Publishing Terms' }));
    await expect(terms.getAllByRole('heading').map((heading) => heading.textContent)).toEqual([
      '1. What is published',
      '2. Before you publish',
      '3. After you publish',
    ]);
    await expect(
      terms.getByText('Everyone who can open the Marketplace can see and use this agent.'),
    ).toBeInTheDocument();
  },
};

/** A skill has its own terms: its full text is published. */
export const Skill: Story = {
  args: { kind: 'skill' },
  play: async ({ canvasElement }) => {
    const terms = within(within(canvasElement).getByRole('region', { name: 'Publishing Terms' }));
    await expect(terms.getByText(/^The full text of this version is published/)).toBeVisible();
    await expect(
      terms.getByText('Everyone who can open the Marketplace can see and use this skill.'),
    ).toBeInTheDocument();
    await expect(terms.queryByText(/this agent/)).not.toBeInTheDocument();
  },
};

/** The terms are higher than their box: the keyboard scrolls them, then goes to the check box. */
export const AgreesByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const terms = canvas.getByRole('region', { name: 'Publishing Terms' });
    await expect(terms.scrollHeight).toBeGreaterThan(terms.clientHeight);
    await userEvent.tab();
    await expect(terms).toHaveFocus();
    await userEvent.tab();
    const box = canvas.getByRole('checkbox', { name: 'I agree with the Publishing Terms.' });
    await expect(box).toHaveFocus();
    await userEvent.keyboard(' ');
    await expect(args.onAgreedChange).toHaveBeenCalledWith(true);
    await waitFor(() => expect(box).toBeChecked());
  },
};

/** The person continued without the tick: the message belongs to the check box. */
export const NotAgreed: Story = {
  args: { showError: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Tick the box to agree with the Publishing Terms.')).toBeVisible();
    await expect(canvas.getByRole('checkbox')).toHaveAccessibleDescription(
      'Tick the box to agree with the Publishing Terms.',
    );
  },
};
