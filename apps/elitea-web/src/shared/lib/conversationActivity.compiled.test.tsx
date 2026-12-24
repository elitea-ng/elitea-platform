/**
 * The hooks that count and list the rows that wait for the person, run through
 * React Compiler as the built app runs them (issue 4602). The plain unit tests
 * run uncompiled, where every render recomputes, so they cannot see a result
 * the compiler kept from an earlier render.
 */
import { act, renderHook } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import * as compiled from './conversationActivity?react-compiler';
import type { ActivityRowFields } from './conversationActivity';

type Module = typeof import('./conversationActivity');
const activity = compiled as Module;

const guid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

const rows: readonly ActivityRowFields[] = [
  { id: guid(5), activity: { state: 'idle' }, lastActivityAt: '2026-10-20T11:00:00Z', unread: false },
  { id: guid(6), activity: { state: 'idle' }, lastActivityAt: '2026-10-20T11:00:00Z', unread: false },
];

const frame = (id: string, state: 'needs_you' | 'idle', at: string): string => JSON.stringify({ conversation_id: id, state, last_activity_at: at });
const live = (id: string, state: 'needs_you' | 'idle', at: string): void =>
  act(() => activity.onActivityEvent(new MessageEvent('conversation_activity', { data: frame(id, state, at) })));

afterEach(() => act(() => activity.resetConversationActivityOverlay()));

describe('the needs-you hooks, compiled', () => {
  it('is really compiled', () => {
    expect(activity.useNeedsYouCount.toString()).toMatch(/\$\[\d+\] !==/);
  });

  it('useNeedsYouCount follows each live event for the same rows', () => {
    const { result } = renderHook(() => activity.useNeedsYouCount(rows));
    expect(result.current).toBe(0);
    live(guid(5), 'needs_you', '2026-10-20T12:00:00Z');
    expect(result.current).toBe(1);
    live(guid(6), 'needs_you', '2026-10-20T12:00:01Z');
    expect(result.current).toBe(2);
    live(guid(5), 'idle', '2026-10-20T12:00:02Z');
    expect(result.current).toBe(1);
  });

  it('useNeedsYouRows follows each live event for the same rows', () => {
    const { result } = renderHook(() => activity.useNeedsYouRows(rows));
    expect(result.current).toEqual([]);
    live(guid(6), 'needs_you', '2026-10-20T12:00:00Z');
    expect(result.current.map((row) => row.id)).toEqual([guid(6)]);
    live(guid(6), 'idle', '2026-10-20T12:00:01Z');
    expect(result.current).toEqual([]);
  });
});
