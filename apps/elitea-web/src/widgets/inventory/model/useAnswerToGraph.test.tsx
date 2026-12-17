/**
 * An Ask answer lands on the canvas (#3972) — a NEW answer only, while the
 * Graph tab is open; a resumed conversation (many turns at once) does not
 * redraw the canvas from old answers.
 */
import { renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { AskTurn } from '@/features/inventory-chat';

import { useAnswerToGraph } from './useAnswerToGraph';

function turn(entityIds?: readonly string[]): AskTurn {
  return { question: 'q', answer: 'a', citations: [], ...(entityIds === undefined ? {} : { entityIds }) };
}

describe('useAnswerToGraph', () => {
  it('merges the entities of a new answer', () => {
    const merge = vi.fn();
    const { rerender } = renderHook(({ turns }) => useAnswerToGraph(turns, merge), {
      initialProps: { turns: [] as readonly AskTurn[] },
    });
    rerender({ turns: [turn(['code:a', 'code:b'])] });
    expect(merge).toHaveBeenCalledExactlyOnceWith(['code:a', 'code:b']);
  });

  it('ignores an answer with no entities, a resumed conversation, and a closed Graph tab', () => {
    const merge = vi.fn();
    const { rerender } = renderHook(
      ({ turns, open }: { turns: readonly AskTurn[]; open: boolean }) => useAnswerToGraph(turns, open ? merge : null),
      { initialProps: { turns: [] as readonly AskTurn[], open: true } },
    );
    rerender({ turns: [turn()], open: true });
    rerender({ turns: [turn(), turn(['x']), turn(['y'])], open: true });
    rerender({ turns: [turn(), turn(['x']), turn(['y']), turn(['z'])], open: false });
    expect(merge).not.toHaveBeenCalled();
  });
});
