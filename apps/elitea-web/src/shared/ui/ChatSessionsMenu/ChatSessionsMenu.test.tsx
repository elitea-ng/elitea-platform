import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ChatSessionsMenu, type ChatSessionSummary } from '.';

const open: ChatSessionSummary = { id: '00000031-0000-4000-8001-000000000000', name: 'Services with no owner', updatedAt: 'Today', resumable: true };
const other: ChatSessionSummary = { id: '00000027-0000-4000-8001-000000000000', name: 'Databases in billing', updatedAt: 'Yesterday', resumable: true };
const stuck: ChatSessionSummary = { id: '00000012-0000-4000-8001-000000000000', name: 'First look', updatedAt: '2 December', resumable: false };

function renderMenu() {
  const onResume = vi.fn();
  const onDelete = vi.fn();
  const user = userEvent.setup();
  renderWithTheme(
    <ChatSessionsMenu
      conversations={[open, other, stuck]}
      currentConversationId={open.id}
      onResume={onResume}
      onDelete={onDelete}
      disabled={false}
      labels={{ open: 'Past chats', remove: 'Delete the chat', removeTitle: 'Delete the chat?' }}
      testIdPrefix="t"
    />,
  );
  return { user, onResume, onDelete };
}

async function openMenu(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole('button', { name: 'Past chats' }));
  return screen.getAllByTestId('t-session-option');
}

describe('ChatSessionsMenu delete (issue 4603)', () => {
  it('holds no interactive element inside a menu item', async () => {
    const { user } = renderMenu();
    for (const row of await openMenu(user)) {
      expect(within(row).queryAllByRole('button')).toEqual([]);
      expect(row.querySelectorAll('button, a, input, [tabindex]:not([tabindex="-1"])')).toHaveLength(0);
    }
  });

  it('describes every row with the delete action, so a screen reader announces it', async () => {
    const { user } = renderMenu();
    for (const row of await openMenu(user)) {
      expect(row).toHaveAccessibleDescription('Delete the chat');
      expect(row).toHaveAttribute('aria-keyshortcuts', 'Delete');
    }
  });

  it('deletes a chat by keyboard, with the same confirmation, and does not open it', async () => {
    const { user, onResume, onDelete } = renderMenu();
    await openMenu(user);
    await user.keyboard('{ArrowDown}{Delete}');
    const dialog = within(await screen.findByRole('dialog', { name: 'Delete the chat?' }));
    expect(dialog.getByText(other.name)).toBeInTheDocument();
    expect(onDelete).not.toHaveBeenCalled();
    await user.click(dialog.getByRole('button', { name: 'Delete' }));
    expect(onDelete).toHaveBeenCalledWith(other);
    expect(onResume).not.toHaveBeenCalled();
  });

  it('takes Backspace as Delete, and returns focus to the row when the person cancels', async () => {
    const { user, onDelete } = renderMenu();
    const rows = await openMenu(user);
    await user.keyboard('{Backspace}');
    const dialog = within(await screen.findByRole('dialog', { name: 'Delete the chat?' }));
    await user.click(dialog.getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(rows[0]).toHaveFocus());
    expect(onDelete).not.toHaveBeenCalled();
  });

  it('deletes a chat that cannot continue, by keyboard and by pointer, and still does not open it', async () => {
    const { user, onResume, onDelete } = renderMenu();
    let rows = await openMenu(user);
    expect(rows[2]).toHaveAttribute('aria-disabled', 'true');
    await user.keyboard('{ArrowDown}{ArrowDown}');
    expect(rows[2]).toHaveFocus();
    await user.keyboard('{Enter}');
    expect(onResume).not.toHaveBeenCalled();
    await user.keyboard('{Delete}');
    let dialog = within(await screen.findByRole('dialog', { name: 'Delete the chat?' }));
    await user.click(dialog.getByRole('button', { name: 'Delete' }));
    expect(onDelete).toHaveBeenLastCalledWith(stuck);
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());

    rows = await openMenu(user);
    await user.click(within(rows[2]!).getByTestId('t-session-delete'));
    dialog = within(await screen.findByRole('dialog', { name: 'Delete the chat?' }));
    await user.click(dialog.getByRole('button', { name: 'Delete' }));
    expect(onDelete).toHaveBeenCalledTimes(2);
    expect(onResume).not.toHaveBeenCalled();
  });

  it('opens a chat that can continue on click and on Enter, and leaves a chat that cannot', async () => {
    const { user, onResume } = renderMenu();
    let rows = await openMenu(user);
    await user.click(rows[2]!);
    expect(onResume).not.toHaveBeenCalled();
    expect(screen.getByRole('menu')).toBeInTheDocument();
    rows[1]!.focus();
    await user.keyboard('{Enter}');
    expect(onResume).toHaveBeenCalledWith(other);
    await waitFor(() => expect(screen.queryByRole('menu')).toBeNull());
    rows = await openMenu(user);
    await user.click(rows[0]!);
    expect(onResume).toHaveBeenLastCalledWith(open);
  });

  it('gives a screen reader without a keyboard its own delete item per row, out of the arrow order', async () => {
    const { user, onDelete } = renderMenu();
    await openMenu(user);
    const proxy = screen.getByRole('menuitem', { name: 'Delete the chat: Databases in billing' });
    // No tabindex: the arrow keys of the menu skip it, as they skip anything that cannot take the focus.
    expect(proxy).not.toHaveAttribute('tabindex');
    await user.keyboard('{ArrowDown}');
    expect(screen.getAllByTestId('t-session-option')[1]).toHaveFocus();
    await user.click(proxy);
    const dialog = within(await screen.findByRole('dialog', { name: 'Delete the chat?' }));
    expect(dialog.getByText(other.name)).toBeInTheDocument();
    await user.click(dialog.getByRole('button', { name: 'Delete' }));
    expect(onDelete).toHaveBeenCalledWith(other);
  });
});
