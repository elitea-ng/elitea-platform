/**
 * The Local work activity hooks, run through React Compiler as the built app
 * runs them (issue 4602). They read the shared overlay of the project stream's
 * frames; compiled, a result that does not take the overlay as an input stays
 * as the first render left it while the arguments stay the same.
 */
import { act, renderHook } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import { onActivityEvent, resetConversationActivityOverlay } from '@/shared/lib/conversationActivity';

import * as compiled from '../model/localThreadActivity?react-compiler';

type Module = typeof import('../model/localThreadActivity');
const activity = compiled as Module;

const guid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

const live = (id: string, state: 'needs_you' | 'idle', at: string): void =>
  act(() =>
    onActivityEvent(new MessageEvent('conversation_activity', { data: JSON.stringify({ conversation_id: id, state, last_activity_at: at }) })),
  );

afterEach(() => act(() => resetConversationActivityOverlay()));

describe('the Local work hooks, compiled', () => {
  it('useLocalThreadActivity is really compiled', () => {
    expect(activity.useLocalThreadActivity.toString()).toMatch(/\$\[\d+\] !==/);
  });

  it('useLocalThreadActivity follows each live event for the same thread', () => {
    const { result } = renderHook(() => activity.useLocalThreadActivity(guid(7), undefined));
    expect(result.current.state).toBe('idle');
    live(guid(7), 'needs_you', '2026-10-20T12:00:00Z');
    expect(result.current.state).toBe('needs_you');
    live(guid(7), 'idle', '2026-10-20T12:00:01Z');
    expect(result.current.state).toBe('idle');
  });

  it('useLocalNeedsYouCount follows each live event for the same threads', () => {
    const threads = [{ id: guid(7) }, { id: guid(8) }];
    const { result } = renderHook(() => activity.useLocalNeedsYouCount('w1', {}, threads));
    expect(result.current).toBe(0);
    live(guid(7), 'needs_you', '2026-10-20T12:00:00Z');
    live(guid(8), 'needs_you', '2026-10-20T12:00:01Z');
    expect(result.current).toBe(2);
    live(guid(7), 'idle', '2026-10-20T12:00:02Z');
    expect(result.current).toBe(1);
  });
});
