import { act, renderHook } from '@testing-library/react';
import type { ReactNode } from 'react';
import { describe, expect, it } from 'vitest';

import { tailStart, TranscriptFollowContext, useTail } from './transcriptTail';

describe('tailStart', () => {
  it('mounts a short list whole and cuts a long one a whole chunk at a time', () => {
    expect(tailStart(0, 50, 50)).toBe(0);
    expect(tailStart(100, 50, 50)).toBe(0);
    expect(tailStart(101, 50, 50)).toBe(50);
    expect(tailStart(149, 50, 50)).toBe(50);
    expect(tailStart(150, 50, 50)).toBe(100);
    expect(tailStart(5000, 50, 50)).toBe(4950);
  });
});

describe('useTail', () => {
  function setup(length: number) {
    const state = { following: true };
    const wrapper = ({ children }: { children: ReactNode }) => <TranscriptFollowContext.Provider value={state.following}>{children}</TranscriptFollowContext.Provider>;
    const hook = renderHook(({ count }) => useTail(count, 10, 10), { wrapper, initialProps: { count: length } });
    return { hook, state };
  }

  it('slides with new entries while the reader follows, and holds still while they read above', () => {
    const { hook, state } = setup(35);
    expect(hook.result.current.start).toBe(20);
    hook.rerender({ count: 55 });
    expect(hook.result.current.start).toBe(40);

    state.following = false;
    hook.rerender({ count: 55 });
    hook.rerender({ count: 200 });
    expect(hook.result.current.start).toBe(40);

    state.following = true;
    hook.rerender({ count: 200 });
    expect(hook.result.current.start).toBe(190);
  });

  it('shows a chunk more on request, and drops it again once the reader is back at the end', () => {
    const { hook, state } = setup(55);
    state.following = false;
    hook.rerender({ count: 55 });
    act(() => hook.result.current.showEarlier());
    expect(hook.result.current.start).toBe(30);
    act(() => hook.result.current.showEarlier());
    expect(hook.result.current.start).toBe(20);

    state.following = true;
    hook.rerender({ count: 55 });
    expect(hook.result.current.start).toBe(40);
  });

  it('answers a request made at the end of a list too short to scroll', () => {
    const { hook } = setup(25);
    expect(hook.result.current.start).toBe(10);
    act(() => hook.result.current.showEarlier());
    expect(hook.result.current.start).toBe(0);
  });
});
