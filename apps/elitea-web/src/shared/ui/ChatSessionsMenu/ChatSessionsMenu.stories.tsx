import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { ChatSessionsMenu, type ChatSessionSummary } from '.';

const current: ChatSessionSummary = {
  id: '00000031-0000-4000-8001-000000000000',
  name: 'Services with no owner',
  updatedAt: 'Today, 10:42',
  resumable: true,
};
const earlier: ChatSessionSummary = {
  id: '00000027-0000-4000-8001-000000000000',
  name: 'Databases in the billing area',
  updatedAt: 'Yesterday, 16:05',
  resumable: true,
};
const old: ChatSessionSummary = {
  id: '00000012-0000-4000-8001-000000000000',
  name: 'First look at the inventory',
  updatedAt: '2 December',
  resumable: false,
};

const meta = {
  title: 'shared/ui/ChatSessionsMenu',
  component: ChatSessionsMenu,
  parameters: { a11y: { test: 'error' } },
  args: {
    conversations: [current, earlier, old],
    currentConversationId: current.id,
    onResume: fn(),
    onDelete: fn(),
    disabled: false,
    labels: { open: 'Past chats', remove: 'Delete the chat', removeTitle: 'Delete the chat?' },
    testIdPrefix: 'story',
  },
} satisfies Meta<typeof ChatSessionsMenu>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The chat on screen is marked. A chat that cannot continue stays in the list, disabled. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.click(body.getByRole('button', { name: 'Past chats' }));
    const rows = body.getAllByTestId('story-session-option');
    await expect(rows).toHaveLength(3);
    await expect(rows[0]).toHaveClass('Mui-selected');
    await expect(rows[1]).not.toHaveClass('Mui-selected');
    await expect(rows[2]).toHaveAttribute('aria-disabled', 'true');
  },
};

export const ResumesByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.tab();
    await expect(body.getByRole('button', { name: 'Past chats' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(body.getAllByTestId('story-session-option')[0]).toHaveFocus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await expect(args.onResume).toHaveBeenCalledWith(earlier);
    await waitFor(() => expect(body.queryByRole('menu')).not.toBeInTheDocument());
  },
};

/** Delete asks first, and does not open the chat of its row. */
export const DeleteIsConfirmed: Story = {
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.click(body.getByRole('button', { name: 'Past chats' }));
    const row = body.getAllByTestId('story-session-option')[1];
    if (row === undefined) throw new Error('the second chat is not in the list');
    await userEvent.click(within(row).getByTestId('story-session-delete'));
    const dialog = within(await body.findByRole('dialog', { name: 'Delete the chat?' }));
    await expect(dialog.getByText(earlier.name)).toBeInTheDocument();
    await expect(args.onDelete).not.toHaveBeenCalled();
    await userEvent.click(dialog.getByRole('button', { name: 'Delete' }));
    await expect(args.onDelete).toHaveBeenCalledWith(earlier);
    await expect(args.onResume).not.toHaveBeenCalled();
  },
};

/** A screen reader on a touch device has no key: each chat has a delete item of its own, named with the chat, and it asks first too. */
export const DeleteForAssistiveTechnology: Story = {
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.click(body.getByRole('button', { name: 'Past chats' }));
    await userEvent.click(body.getByRole('menuitem', { name: `Delete the chat: ${earlier.name}` }));
    const dialog = within(await body.findByRole('dialog', { name: 'Delete the chat?' }));
    await expect(args.onDelete).not.toHaveBeenCalled();
    await userEvent.click(dialog.getByRole('button', { name: 'Delete' }));
    await expect(args.onDelete).toHaveBeenCalledWith(earlier);
    await expect(args.onResume).not.toHaveBeenCalled();
  },
};

/** An answer is in progress: the list does not open. */
export const Disabled: Story = {
  args: { disabled: true },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByRole('button', { name: 'Past chats' })).toBeDisabled();
  },
};

/** A chat without a name shows its id. */
export const WithoutAName: Story = {
  args: { conversations: [{ ...current, name: '' }] },
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.click(body.getByRole('button', { name: 'Past chats' }));
    await expect(body.getByTestId('story-session-option')).toHaveTextContent('00000031-0000-4000-8001-000000000000');
  },
};

/** No past chats: no button. */
export const NoSessions: Story = {
  args: { conversations: [] },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).queryByRole('button')).not.toBeInTheDocument();
  },
};
