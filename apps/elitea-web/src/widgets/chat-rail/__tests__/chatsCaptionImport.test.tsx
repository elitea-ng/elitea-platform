/**
 * Issue 4834: "Import chat" sits in the Chats caption's "⋯" menu, for a person
 * who may create a chat, and only then.
 */
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';

import { ChatsCaption } from '../ui/ChatsCaption';

function renderCaption(onImportChat?: () => void): void {
  render(
    <AppProviders>
      <ChatsCaption open onToggle={() => undefined} onExpand={() => undefined} onNewChat={() => undefined} onImportChat={onImportChat} surface="sideBar" />
    </AppProviders>,
  );
}

describe('ChatsCaption import (issue 4834)', () => {
  it('offers Import chat in the options menu and calls the handler', async () => {
    const onImportChat = vi.fn();
    renderCaption(onImportChat);
    await userEvent.click(screen.getByTestId('shell-chats-options'));
    await userEvent.click(await screen.findByTestId('shell-chats-import'));
    expect(onImportChat).toHaveBeenCalledTimes(1);
  });

  it('has no options menu to import from without the handler', () => {
    renderCaption();
    expect(screen.queryByTestId('shell-chats-options')).toBeNull();
  });
});
