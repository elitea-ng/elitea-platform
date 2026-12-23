import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { QueuedMessages } from '.';

const meta = {
  title: 'shared/ui/QueuedMessages',
  component: QueuedMessages,
  parameters: { a11y: { test: 'error' } },
  args: {
    items: [
      { id: 'first', text: 'Compare it with the last release' },
      { id: 'second', text: 'Then write the summary for the team' },
    ],
    onSendNow: fn(),
    onEdit: fn(),
    onRemove: fn(),
  },
  decorators: [
    (Story) => (
      <Box sx={{ maxWidth: '30rem' }}>
        <Story />
      </Box>
    ),
  ],
} satisfies Meta<typeof QueuedMessages>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The oldest message is first, and each icon acts on the message of its row. */
export const Default: Story = {
  play: async ({ canvasElement, args }) => {
    const queue = within(within(canvasElement).getByRole('region', { name: 'Queued' }));
    const rows = queue.getAllByTestId('queued-message');
    await expect(rows.map((row) => row.textContent)).toEqual(args.items.map((item) => item.text));
    const second = rows[1];
    if (second === undefined) throw new Error('the second message is not in the queue');
    await userEvent.click(within(second).getByRole('button', { name: 'Edit' }));
    await expect(args.onEdit).toHaveBeenCalledWith('second');
    await userEvent.click(within(second).getByRole('button', { name: 'Remove' }));
    await expect(args.onRemove).toHaveBeenCalledWith('second');
    await expect(args.onSendNow).not.toHaveBeenCalled();
  },
};

/** Tab goes through the icons of a row in their order: send now, edit, remove. */
export const SendsNowByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const row = within(canvasElement).getAllByTestId('queued-message')[0];
    if (row === undefined) throw new Error('the queue is empty');
    await userEvent.tab();
    await expect(within(row).getByRole('button', { name: 'Send now' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onSendNow).toHaveBeenCalledWith('first');
    await userEvent.tab();
    await expect(within(row).getByRole('button', { name: 'Edit' })).toHaveFocus();
    await userEvent.tab();
    await expect(within(row).getByRole('button', { name: 'Remove' })).toHaveFocus();
  },
};

const LONG_TEXT =
  'Read the three reports from the last quarter, take the numbers of each region and put them in one table with a short conclusion';

/** A long message stays on one line, and its icons stay in the row. The title holds the full text. */
export const LongMessage: Story = {
  args: { items: [{ id: 'long', text: LONG_TEXT }] },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const text = canvas.getByTitle(LONG_TEXT);
    await expect(text.scrollWidth).toBeGreaterThan(text.clientWidth);
    const queue = canvas.getByRole('region', { name: 'Queued' }).getBoundingClientRect();
    const remove = canvas.getByRole('button', { name: 'Remove' }).getBoundingClientRect();
    await expect(remove.right).toBeLessThanOrEqual(queue.right);
  },
};

/** An empty queue draws nothing. */
export const Empty: Story = {
  args: { items: [] },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).queryByRole('region')).not.toBeInTheDocument();
  },
};
