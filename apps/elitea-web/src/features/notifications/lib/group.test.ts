import { describe, expect, it } from 'vitest';

import type { NormalizedNotification } from '../api/normalize';
import { groupNotifications } from './group';

function row(id: string, createdAt: string, meta: Record<string, unknown>, extra: Record<string, unknown> = {}): NormalizedNotification {
  return { id, eventType: 'security_signal', createdAt, isSeen: false, meta, ...extra } as unknown as NormalizedNotification;
}

const chain = { kind: 'signal', signalType: 'platform.chain_broken', severity: 'critical', linkScope: 'central' };

describe('groupNotifications', () => {
  it('collapses equal signals into one group with every id, the newest as the face', () => {
    const groups = groupNotifications([
      row('a', '2026-12-28T10:00:00Z', { ...chain, signalId: '1' }),
      row('b', '2026-12-28T11:00:00Z', { ...chain, signalId: '2' }),
      row('c', '2026-12-28T09:00:00Z', { ...chain, signalId: '3' }),
    ]);
    expect(groups).toHaveLength(1);
    expect(groups[0]).toMatchObject({ count: 3, ids: ['b', 'a', 'c'] });
    expect(groups[0]?.latest.id).toBe('b');
  });

  it('turns 73 old rows of one signal, each with its own signal id, into one group', () => {
    const rows = Array.from({ length: 73 }, (_, i) => row(`r${i}`, `2026-12-28T10:${String(i % 60).padStart(2, '0')}:00Z`, { ...chain, signalId: `s${i}`, message: 'Critical security signal platform.chain_broken on the platform.' }));
    const groups = groupNotifications(rows);
    expect(groups).toHaveLength(1);
    expect(groups[0]?.count).toBe(73);
    expect(new Set(groups[0]?.ids).size).toBe(73);
  });

  it('keeps different types, severities and read states apart', () => {
    const groups = groupNotifications([
      row('a', '2026-12-28T10:00:00Z', chain),
      row('b', '2026-12-28T10:01:00Z', { ...chain, signalType: 'platform.sink_changed' }),
      row('c', '2026-12-28T10:02:00Z', { ...chain, severity: 'high' }),
      row('d', '2026-12-28T10:03:00Z', chain, { isSeen: true }),
    ]);
    expect(groups.map((group) => group.ids)).toEqual([['d'], ['c'], ['b'], ['a']]);
  });

  it('keeps rows with different sentences apart', () => {
    const groups = groupNotifications([
      row('a', '2026-12-28T10:00:00Z', { message: 'one' }, { eventType: 'x' }),
      row('b', '2026-12-28T10:01:00Z', { message: 'two' }, { eventType: 'x' }),
    ]);
    expect(groups).toHaveLength(2);
  });

  it('orders groups by their newest row', () => {
    const groups = groupNotifications([
      row('a', '2026-12-28T08:00:00Z', chain),
      row('b', '2026-12-28T12:00:00Z', { ...chain, signalType: 'platform.sink_changed' }),
      row('c', '2026-12-28T13:00:00Z', chain),
    ]);
    expect(groups.map((group) => group.latest.id)).toEqual(['c', 'b']);
  });
});
