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

  it('forgets the ask when the selected project changes before the chat box has looked', () => {
    const { result, rerender } = renderHook(({ project }: { project?: string }) => useNewChatTemplate(project), { initialProps: { project: '1' } });
    act(() => result.current.arm());
    expect(result.current.request).toBeDefined();
    rerender({ project: '2' });
    expect(result.current.request).toBeUndefined();
    // Back in the first project it is still void: the click was made for the project the person left.
    rerender({ project: '1' });
    expect(result.current.request).toBeUndefined();
  });

  it('lets a click made before any project was selected serve the first project that shows up', () => {
    const { result, rerender } = renderHook(({ project }: { project?: string }) => useNewChatTemplate(project), { initialProps: {} });
    act(() => result.current.arm());
    rerender({ project: '3' });
    expect(result.current.request).toBeDefined();
  });
});
