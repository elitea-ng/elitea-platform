import { act, renderHook } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { setNodeYamlInvalid } from '@/shared/lib/nodeYamlInvalid';

import { useHeldNodeSelection } from './useHeldNodeSelection';

describe('useHeldNodeSelection (#3785)', () => {
  afterEach(() => setNodeYamlInvalid(false));

  it('follows the selection while the node YAML is valid', () => {
    const { result, rerender } = renderHook(({ id }) => useHeldNodeSelection(id, vi.fn()), { initialProps: { id: 'a' } });
    rerender({ id: 'b' });
    expect(result.current.shownId).toBe('b');
    expect(result.current.blocked).toBe(false);
  });

  it('holds the shown node while invalid; keep editing re-selects it, discard moves on', () => {
    const onSelect = vi.fn();
    const { result, rerender } = renderHook(({ id }) => useHeldNodeSelection(id, onSelect), { initialProps: { id: 'a' } });
    act(() => setNodeYamlInvalid(true));
    rerender({ id: 'b' });
    expect(result.current.shownId).toBe('a');
    expect(result.current.blocked).toBe(true);

    act(() => result.current.keepEditing());
    expect(onSelect).toHaveBeenCalledWith('a');
    expect(result.current.blocked).toBe(false);

    rerender({ id: 'c' });
    expect(result.current.blocked).toBe(true);
    act(() => result.current.discard());
    expect(result.current.shownId).toBe('c');
    expect(result.current.blocked).toBe(false);
  });
});
