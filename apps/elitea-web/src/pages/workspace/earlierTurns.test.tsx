import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import type { WorkspaceTurn } from '@/features/workspace';
import type { StoredTurn } from '@/shared/desktop/workspaceIpc';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ThreadTurns } from './earlierTurns';

const stored = (index: number): StoredTurn => ({ turn_id: `h${index}`, prompt: `recorded ${index}`, state: 'finished', events: [], events_truncated: false }) as unknown as StoredTurn;

describe('ThreadTurns', () => {
  it('mounts the newest turns under one "Show earlier turns", history and this session together', async () => {
    const live = Array.from({ length: 15 }, (_, index) => ({ turnId: `s${index}`, view: { phase: null, items: [], approvals: [] } }));
    const turn = { earlier: live, turnId: null, busy: false } as unknown as WorkspaceTurn;
    renderWithTheme(
      <ThreadTurns
        earlier={{ history: { kind: 'local', turns: Array.from({ length: 12 }, (_, index) => stored(index)) }, shown: new Set() }}
        current={{ turn, prompts: live.map((_, index) => `sent ${index}`), promptImages: [] }}
      />,
    );
    // 27 turns, the last 17 mounted: no recorded one is left but the newest two.
    expect(screen.getAllByTestId('history-turn')).toHaveLength(2);
    expect(screen.getAllByTestId('your-prompt')).toHaveLength(17);
    expect(screen.getAllByTestId('thread-show-earlier')).toHaveLength(1);
    await userEvent.click(screen.getByTestId('thread-show-earlier'));
    expect(screen.queryByTestId('thread-show-earlier')).toBeNull();
    expect(screen.getAllByTestId('history-turn')).toHaveLength(12);
  });
});
