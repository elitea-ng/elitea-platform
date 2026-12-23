import { act, renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { useOrchestratorModeState } from './useOrchestratorModeState';

interface Props { readonly key?: string | undefined; readonly createdKey?: string | undefined }

function mount(initialProps: Props = {}) {
  return renderHook(({ key, createdKey }: Props) => useOrchestratorModeState({ key, createdKey }, false), { initialProps });
}

describe('useOrchestratorModeState (issue 4089)', () => {
  it('stays off after the first send of a new chat creates the conversation', () => {
    const { result, rerender } = mount();
    expect(result.current.enabled).toBe(true);
    act(() => result.current.binding?.onToggle());
    rerender({ key: 'orch-created', createdKey: 'orch-created' });
    expect(result.current.enabled).toBe(false);
  });

  it('is on in the next new chat, and the first chat keeps its choice', () => {
    const { result, rerender } = mount({ key: 'orch-a' });
    act(() => result.current.binding?.onToggle());
    rerender({});
    expect(result.current.enabled).toBe(true);
    rerender({ key: 'orch-a' });
    expect(result.current.enabled).toBe(false);
  });

  it('does not carry the choice of an unsent new chat into a conversation opened from the list', () => {
    const { result, rerender } = mount({ createdKey: 'orch-earlier' });
    act(() => result.current.binding?.onToggle());
    rerender({ key: 'pending:7', createdKey: 'orch-earlier' });
    expect(result.current.enabled).toBe(true);
    rerender({ key: 'orch-b', createdKey: 'orch-earlier' });
    expect(result.current.enabled).toBe(true);
  });

  it('keeps the choice of the conversation this chat created when a later new chat goes back to it', () => {
    const { result, rerender } = mount();
    rerender({ key: 'orch-back', createdKey: 'orch-back' });
    act(() => result.current.binding?.onToggle());
    rerender({ createdKey: 'orch-back' });
    expect(result.current.enabled).toBe(true);
    rerender({ key: 'orch-back', createdKey: 'orch-back' });
    expect(result.current.enabled).toBe(false);
  });

  it('is absent on the agents page', () => {
    const { result } = renderHook(() => useOrchestratorModeState({ key: undefined }, true));
    expect(result.current).toEqual({ enabled: undefined, binding: undefined });
  });
});
