import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { ChatBoxInvite } from './hooks/useChatBoxInvite';
import { ChatBoxInvitePicker } from './ChatBoxInvitePicker';

function invite(overrides: Partial<ChatBoxInvite['picker']> = {}): ChatBoxInvite {
  return { menu: { count: 0, onOpen: vi.fn() }, wrapCreated: (onCreated) => onCreated, waiting: [], picker: { open: false, onClose: vi.fn(), onAddUsers: vi.fn(), selected: [], participants: [], error: undefined, onDismissError: vi.fn(), ...overrides } };
}

describe('ChatBoxInvitePicker', () => {
  it('shows nothing while closed and no failure is held', () => {
    render(<ChatBoxInvitePicker invite={invite()} />);
    expect(screen.queryByTestId('add-participants-dialog')).not.toBeInTheDocument();
    expect(screen.queryByTestId('chat-invite-error-toast')).not.toBeInTheDocument();
  });

  it('says why the people were not added', () => {
    render(<ChatBoxInvitePicker invite={invite({ error: 'Could not add Ada to this chat. Add them from Participants.' })} />);
    expect(screen.getByText(/Could not add Ada to this chat/)).toBeInTheDocument();
  });
});
