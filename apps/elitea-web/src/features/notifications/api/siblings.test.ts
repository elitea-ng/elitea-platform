import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../../test/setup';
import { groupNotifications } from '../lib/group';
import type { NormalizedNotification } from './normalize';
import { idsToMarkRead } from './siblings';

const PROJECT = '00000007-0000-4000-8001-000000000000';
const MESSAGE = 'Critical security signal platform.chain_broken on the platform.';
const wire = (i: number) => ({
  id: `0000${String(i).padStart(4, '0')}-0000-4000-8001-000000000000`,
  event_type: 'security_signal',
  created_at: '2026-12-28T10:00:00Z',
  is_seen: false,
  meta: { kind: 'signal', signal_id: `s${i}`, signal_type: 'platform.chain_broken', severity: 'critical', scope: 'central', message: MESSAGE },
});

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('idsToMarkRead', () => {
  it('adds the unread rows of the same group that the list has not loaded, with one search', async () => {
    let query = '';
    server.use(
      http.get(`/api/v2/notifications/notifications/prompt_lib/${PROJECT}`, ({ request }) => {
        query = new URL(request.url).search;
        const rows = Array.from({ length: 73 }, (_, i) => wire(i));
        return HttpResponse.json({ total: 73, rows });
      }),
    );
    const loaded = [0, 1].map((i) => ({ id: wire(i).id, eventType: 'security_signal', createdAt: wire(i).created_at, isSeen: false, meta: { kind: 'signal', signalId: `s${i}`, signalType: 'platform.chain_broken', severity: 'critical', linkScope: 'central', message: MESSAGE } }) as unknown as NormalizedNotification);
    const [group] = groupNotifications(loaded);
    const ids = await idsToMarkRead(PROJECT, group!);
    expect(ids).toHaveLength(73);
    expect(query).toContain('only_new=true');
    expect(query).toContain('limit=1000');
  });

  it('sends what the group holds when the search fails', async () => {
    server.use(http.get(`/api/v2/notifications/notifications/prompt_lib/${PROJECT}`, () => HttpResponse.json({}, { status: 500 })));
    const row = { id: wire(1).id, eventType: 'security_signal', createdAt: wire(1).created_at, isSeen: false, meta: { message: MESSAGE, signalType: 'x' } } as unknown as NormalizedNotification;
    const [group] = groupNotifications([row]);
    expect(await idsToMarkRead(PROJECT, group!)).toEqual([row.id]);
  });
});
