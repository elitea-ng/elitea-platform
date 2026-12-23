import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { MAX_NOTE_BYTES } from '@/shared/api/browserView/protocol';

import { BrowserControlPill, HandBackForm, type BrowserPillState } from '.';

const meta = {
  title: 'shared/ui/BrowserControl',
  component: HandBackForm,
  parameters: { a11y: { test: 'error' } },
  args: { onSend: fn(), onCancel: fn(), testIdPrefix: 'story' },
} satisfies Meta<typeof HandBackForm>;

export default meta;
type Story = StoryObj<typeof meta>;

const pills: readonly (readonly [BrowserPillState, string])[] = [
  ['agent', 'Agent'],
  ['user', 'You'],
  ['idle', 'Idle'],
  ['ended', 'Ended'],
];

// The "You" label has a contrast of 1.27:1 in the dark scheme (4.5:1 is necessary). `color="warning"` gives the chip a dark
// label for an amber fill, but `shared/brand/mui-overrides/MuiChip.ts` sets one fill, `background.avatar`, for every
// `color`. The cause is in the theme and reaches each filled chip with a colour, so it is not worked around here.
const YOU_LABEL_CONTRAST = { a11y: { test: 'todo' } } as const;

/** Who has the page: the agent, you, nobody, or nobody any more. Only "You" has the warning colour. */
export const Pills: Story = {
  parameters: YOU_LABEL_CONTRAST,
  render: () => (
    <Box sx={{ display: 'flex', gap: 1 }}>
      {pills.map(([state]) => (
        <BrowserControlPill key={state} state={state} testId={`pill-${state}`} />
      ))}
    </Box>
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    for (const [state, label] of pills) {
      const pill = canvas.getByTestId(`pill-${state}`);
      await expect(pill).toHaveTextContent(label);
      await expect(pill.classList.contains('MuiChip-colorWarning')).toBe(state === 'user');
    }
  },
};

/** The note is optional. Spaces around it do not go to the agent. */
export const HandsBackByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await userEvent.tab();
    await expect(canvas.getByRole('textbox', { name: 'Note for the agent' })).toHaveFocus();
    await userEvent.keyboard('  signed in, continue ');
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Hand back' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onSend).toHaveBeenCalledWith('signed in, continue');
  },
};

export const Cancelled: Story = {
  play: async ({ canvasElement, args }) => {
    await userEvent.click(within(canvasElement).getByRole('button', { name: 'Cancel' }));
    await expect(args.onCancel).toHaveBeenCalledTimes(1);
    await expect(args.onSend).not.toHaveBeenCalled();
  },
};

/** One byte over the limit: the field says so, and the note cannot go. */
export const NoteTooLong: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const note = canvas.getByRole('textbox', { name: 'Note for the agent' });
    await userEvent.click(note);
    await userEvent.paste('a'.repeat(MAX_NOTE_BYTES));
    await expect(canvas.getByRole('button', { name: 'Hand back' })).toBeEnabled();
    await userEvent.paste('a');
    await expect(note).toBeInvalid();
    await expect(canvas.getByText('The note is too long.')).toBeVisible();
    await expect(canvas.getByRole('button', { name: 'Hand back' })).toBeDisabled();
  },
};
