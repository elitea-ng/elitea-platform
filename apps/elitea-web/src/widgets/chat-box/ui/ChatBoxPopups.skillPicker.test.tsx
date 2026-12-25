/**
 * The skill picker's trust badge and "Pin to this conversation" action (skills epic 2169, ADR-0050 amendment 1, A1.5;
 * ADR-0051 amendment 1, A1.6).
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ChatBoxPopups, type ChatBoxPopupsProps } from './ChatBoxPopups';

type Item = ChatBoxPopupsProps['skill']['filteredItems'][number];

function item(name: string, extra: Partial<Item> = {}): Item {
  return { name, skillId: name, isToolkit: false, isProject: true, ...extra };
}

function props(items: readonly Item[], onPin?: ChatBoxPopupsProps['skill']['onPin']): ChatBoxPopupsProps {
  return {
    recommendations: { show: false, onSelectParticipant: vi.fn(), onClose: vi.fn(), existingParticipants: [], projectId: '00000005-0000-4000-8001-000000000000' },
    userMentions: { isProcessingAtSymbol: false, hasOtherUsers: false, users: [], atQuery: '', onSelectUser: vi.fn(), onClose: vi.fn() },
    slash: { phase: 'idle' } as unknown as ChatBoxPopupsProps['slash'],
    skill: { isActive: true, filteredItems: items, highlightedIndex: 0, onSelectTool: vi.fn(), onPin },
  };
}

describe('the skill picker', () => {
  it('marks an untrusted skill and a pinned one, and offers Pin only on a project skill that is not pinned', () => {
    renderWithTheme(
      <ChatBoxPopups
        {...props(
          [
            item('foreign', { untrusted: true }),
            item('mine', { pinned: true }),
            item('plain'),
            item('from-agent', { isProject: false }),
          ],
          vi.fn(() => Promise.resolve()),
        )}
      />,
    );
    expect(screen.getByText('Untrusted')).toBeInTheDocument();
    expect(screen.getByText('Untrusted')).toHaveAttribute('title', expect.stringContaining('quoted data'));
    expect(screen.getByText('Pinned')).toBeInTheDocument();
    // foreign and plain can be pinned; the pinned one and the agent's own skill cannot.
    expect(screen.getAllByRole('button', { name: 'Pin to this conversation' })).toHaveLength(2);
  });

  it('shows no Pin action while the chat has no saved conversation', () => {
    renderWithTheme(<ChatBoxPopups {...props([item('plain')])} />);
    expect(screen.queryByRole('button', { name: 'Pin to this conversation' })).not.toBeInTheDocument();
  });

  it('pins the row it was clicked on, without picking it', async () => {
    const onPin = vi.fn(() => Promise.resolve());
    const built = props([item('plain')], onPin);
    renderWithTheme(<ChatBoxPopups {...built} />);
    await userEvent.setup().click(screen.getByRole('button', { name: 'Pin to this conversation' }));
    expect(onPin).toHaveBeenCalledWith(expect.objectContaining({ name: 'plain' }));
    expect(built.skill.onSelectTool).not.toHaveBeenCalled();
  });

  it('says so when the pin is refused', async () => {
    const onPin = vi.fn(() => Promise.reject(new Error('409')));
    renderWithTheme(<ChatBoxPopups {...props([item('plain')], onPin)} />);
    await userEvent.setup().click(screen.getByRole('button', { name: 'Pin to this conversation' }));
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('could not be pinned'));
  });
});

describe('an "@" query with a space (issue 4079)', () => {
  const mention = (atQuery: string, onClose: () => void): ChatBoxPopupsProps => {
    const base = props([]);
    return {
      ...base,
      skill: { ...base.skill, isActive: false },
      userMentions: { ...base.userMentions, isProcessingAtSymbol: true, hasOtherUsers: true, users: [{ id: '1', name: 'Ana Lima' }], atQuery, onClose },
    };
  };

  it('stays open while a name holds it, and ends when no name does', () => {
    const onClose = vi.fn();
    const { rerender } = renderWithTheme(<ChatBoxPopups {...mention('@ana l', onClose)} />);
    expect(screen.getByText('Ana Lima')).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    rerender(<ChatBoxPopups {...mention('@ana please', onClose)} />);
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('ends after a complete name, so Enter sends "@Ana " and does not pick "Ana Lima"', () => {
    const onClose = vi.fn();
    const both = (atQuery: string): ChatBoxPopupsProps => {
      const base = mention(atQuery, onClose);
      return { ...base, userMentions: { ...base.userMentions, users: [{ id: '1', name: 'Ana Lima' }, { id: '00000002-0000-4000-8001-000000000000', name: 'Ana' }] } };
    };
    const { rerender } = renderWithTheme(<ChatBoxPopups {...both('@ana')} />);
    expect(onClose).not.toHaveBeenCalled();
    rerender(<ChatBoxPopups {...both('@ana ')} />);
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('ends a "#" query on the chat\'s agents after a complete name too', () => {
    const onCloseHash = vi.fn();
    const base = mention('', vi.fn());
    const agents = { agents: [{ participantId: '00000002-0000-4000-8001-000000000000', name: 'Ana Lima' }], names: ['Ana', 'Ana Lima'], hashOpen: true, hashQuery: '#ana ', onSelectHash: vi.fn(), onCloseHash };
    renderWithTheme(<ChatBoxPopups {...base} userMentions={{ ...base.userMentions, isProcessingAtSymbol: false }} agents={agents} />);
    expect(onCloseHash).toHaveBeenCalledOnce();
  });
});
