/**
 * An Ask answer lands on the canvas (#3972) — a NEW answer only, while the
 * Graph tab is open. "New" is the controller's `answered` turn, not the
 * transcript's length: a resumed conversation can grow the transcript by
 * exactly one turn (0 to 1), and must not redraw the canvas.
 */
import { renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { AskTurn } from '@/features/inventory-chat';

import { useAnswerToGraph } from './useAnswerToGraph';

function turn(entityIds?: readonly string[]): AskTurn {
  return { question: 'q', answer: 'a', citations: [], ...(entityIds === undefined ? {} : { entityIds }) };
}

type Props = { answered: AskTurn | null; open: boolean };

const START: Props = { answered: null, open: true };

function mount(merge: (ids: readonly string[]) => void) {
  return renderHook(({ answered, open }: Props) => useAnswerToGraph(answered, open ? merge : null), {
    initialProps: START,
  });
}

describe('useAnswerToGraph', () => {
  it('merges the entities of a new answer, once', () => {
    const merge = vi.fn();
    const { rerender } = mount(merge);
    const answer = turn(['code:a', 'code:b']);
    rerender({ answered: answer, open: true });
    rerender({ answered: answer, open: true });
    expect(merge).toHaveBeenCalledExactlyOnceWith(['code:a', 'code:b']);
  });

  it('does nothing for a resumed conversation: no new answered turn, whatever the transcript did', () => {
    const merge = vi.fn();
    const { rerender } = mount(merge);
    // The transcript went from 0 to 1 turn by `resume`; `answered` stayed null.
    rerender({ answered: null, open: true });
    expect(merge).not.toHaveBeenCalled();
  });

  it('ignores an answer with no entities, and consumes one that arrived while the Graph tab was closed', () => {
    const merge = vi.fn();
    const { rerender } = mount(merge);
    rerender({ answered: turn(), open: true });
    rerender({ answered: turn(['z']), open: false });
    rerender({ answered: null, open: true });
    expect(merge).not.toHaveBeenCalled();
  });

  it('does not replay an answer when the Graph tab opens after it arrived', () => {
    const merge = vi.fn();
    const { rerender } = mount(merge);
    const answer = turn(['late']);
    rerender({ answered: answer, open: false });
    rerender({ answered: answer, open: true });
    expect(merge).not.toHaveBeenCalled();
  });
});
