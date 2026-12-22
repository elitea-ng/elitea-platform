import { act, renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { useNewChatTemplate } from './useNewChatTemplate';

describe('useNewChatTemplate', () => {
  it('asks only after a "New chat" click, and forgets the ask once the chat box has looked', () => {
    const { result } = renderHook(() => useNewChatTemplate());
    expect(result.current.request).toBeUndefined();
    act(() => result.current.arm());
    expect(result.current.request).toBeDefined();
    act(() => result.current.request?.consume());
    expect(result.current.request).toBeUndefined();
  });

  it('keeps the names a template left out until they are dismissed or the next click', () => {
    const { result } = renderHook(() => useNewChatTemplate());
    act(() => result.current.arm());
    act(() => result.current.request?.onSkipped(['Triage']));
    expect(result.current.skipped).toEqual(['Triage']);
    act(() => result.current.dismiss());
    expect(result.current.skipped).toEqual([]);
    act(() => result.current.request?.onSkipped(['A']));
    act(() => result.current.arm());
    expect(result.current.skipped).toEqual([]);
  });
});
