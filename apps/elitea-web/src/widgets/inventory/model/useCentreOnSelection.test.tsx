/**
 * Only a selection made off the canvas recentres it (issue 3972 review):
 * before, every selection did, so a click on a node near the edge slid the
 * whole view, and a double-click expand animated twice.
 */
import { act, renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { useCentreOnSelection } from './useCentreOnSelection';

function mount() {
  const centre = vi.fn();
  const select = vi.fn();
  const view = renderHook(({ selectedId }: { selectedId: string | null }) => useCentreOnSelection(selectedId, centre, select), {
    initialProps: { selectedId: null as string | null },
  });
  return { ...view, centre, select };
}

describe('useCentreOnSelection', () => {
  it('centres a selection made elsewhere', () => {
    const { rerender, centre } = mount();
    rerender({ selectedId: 'a' });
    expect(centre).toHaveBeenCalledExactlyOnceWith('a');
  });

  it('does not centre a node picked on the canvas, and passes the pick on', () => {
    const { result, rerender, centre, select } = mount();
    act(() => {
      result.current('b');
    });
    expect(select).toHaveBeenCalledWith('b');
    rerender({ selectedId: 'b' });
    expect(centre).not.toHaveBeenCalled();
  });

  it('centres again once the selection comes from elsewhere after a canvas pick', () => {
    const { result, rerender, centre } = mount();
    act(() => {
      result.current('b');
    });
    rerender({ selectedId: 'b' });
    rerender({ selectedId: 'c' });
    expect(centre).toHaveBeenCalledExactlyOnceWith('c');
  });
});
