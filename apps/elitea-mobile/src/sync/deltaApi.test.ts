import { DeltaShapeError, fetchConversationChanges, fetchMessageChanges, fetchNotificationChanges } from '@/sync/deltaApi';
import {
  conversationDelta,
  conversationRow,
  conversationTombstone,
  messageDelta,
  messageRow,
  notificationDelta,
  notificationRow,
  tombstone,
} from '@/sync/__fixtures__/wp6';
import { FAKE_ORIGIN, fakeServer } from '@/test/fakeServer';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

beforeEach(() => {
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: FAKE_ORIGIN, projectId: gid(7) });
  setCredential({ kind: 'pat', token: 't' });
  jest.spyOn(console, 'warn').mockImplementation(() => {});
});
afterEach(() => jest.restoreAllMocks());

describe('delta requests', () => {
  it('lists conversations with the fixed mine=true filter, limit 100 and the cursor', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/conversations/prompt_lib/${gid(7)}`, { status: 200, body: conversationDelta([conversationRow(1)]) });
    const page = await fetchConversationChanges(server.client, gid(7), 'abc');
    const url = server.requests[0].url;
    expect(url.pathname).toBe(`/api/v2/elitea_core/conversations/prompt_lib/${gid(7)}`);
    expect(Object.fromEntries(url.searchParams)).toEqual({ mine: 'true', limit: '100', changes_since: 'abc' });
    expect(page.rows.map((r) => r.id)).toEqual([gid(1)]);
    expect(page.hasMore).toBe(false);
  });

  it('sends the archived mode when asked (client contract 1.10: on every delta call), on both lists', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/conversations/prompt_lib/${gid(7)}`, { status: 200, body: conversationDelta([conversationRow(1, { is_archived: true })]) });
    server.on('GET', `/elitea_core/conversations/prompt_lib/${gid(7)}?source=local_work`, { status: 200, body: conversationDelta([]) });
    const page = await fetchConversationChanges(server.client, gid(7), 'abc', undefined, 'chat', { archived: 'include' });
    await fetchConversationChanges(server.client, gid(7), 'abc', undefined, 'local_work', { archived: 'include' });
    expect(Object.fromEntries(server.requests[0].url.searchParams)).toEqual({ mine: 'true', limit: '100', changes_since: 'abc', archived: 'include' });
    expect(server.requests[1].url.searchParams.get('archived')).toBe('include');
    expect(page.rows[0].is_archived).toBe(true);
  });

  it('reads a transcript by the conversation GUID', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/messages/prompt_lib/${gid(7)}/${gid(42)}`, {
      status: 200,
      body: messageDelta([messageRow(5)], { tombstones: [tombstone(4)] }),
    });
    const page = await fetchMessageChanges(server.client, gid(7), gid(42), '0');
    expect(server.requests[0].url.pathname).toBe(`/api/v2/elitea_core/messages/prompt_lib/${gid(7)}/${gid(42)}`);
    expect(page.rows[0].id).toBe(gid(5));
    expect(page.tombstones).toEqual([{ id: gid(4), reason: 'deleted', deleted_at: tombstone(4).deleted_at }]);
  });

  it('sends nothing but limit and the cursor for notifications (anything else is a 400)', async () => {
    const server = fakeServer();
    server.on('GET', `/notifications/notifications/prompt_lib/${gid(7)}`, { status: 200, body: notificationDelta([notificationRow(1)]) });
    await fetchNotificationChanges(server.client, gid(7), '0');
    expect(Object.fromEntries(server.requests[0].url.searchParams)).toEqual({ limit: '100', changes_since: '0' });
  });
});

describe('delta validation', () => {
  it('accepts Go null slices as empty', async () => {
    const server = fakeServer();
    server.on('GET', '/elitea_core/messages/', { status: 200, body: messageDelta(null, { tombstones: null }) });
    const page = await fetchMessageChanges(server.client, gid(7), gid(42), '0');
    expect(page.rows).toEqual([]);
    expect(page.tombstones).toEqual([]);
  });

  it('skips a malformed row or tombstone instead of failing the page', async () => {
    const server = fakeServer();
    server.on('GET', '/elitea_core/conversations/', {
      status: 200,
      body: conversationDelta([conversationRow(1), { id: 'x' }, conversationRow(2)], {
        tombstones: [conversationTombstone(3), { id: -1, reason: 'deleted', deleted_at: '' }, { id: 5, uuid: null, reason: 'deleted', deleted_at: '' }],
      }),
    });
    const page = await fetchConversationChanges(server.client, gid(7), '0');
    expect(page.rows.map((r) => r.id)).toEqual([gid(1), gid(2)]);
    expect(page.tombstones.map((t) => t.id)).toEqual([gid(3)]);
  });

  it('refuses a legacy page (a server without incremental sync)', async () => {
    const server = fakeServer();
    server.on('GET', '/elitea_core/conversations/', { status: 200, body: { total: 1, rows: [conversationRow(1)] } });
    await expect(fetchConversationChanges(server.client, gid(7), '0')).rejects.toBeInstanceOf(DeltaShapeError);
  });

  it('keeps unknown tombstone reasons (they are removals too)', async () => {
    const server = fakeServer();
    server.on('GET', '/notifications/', {
      status: 200,
      body: notificationDelta([], { tombstones: [{ ...tombstone(9), reason: 'access_revoked' }] }),
    });
    const page = await fetchNotificationChanges(server.client, gid(7), '0');
    expect(page.tombstones.map((t) => t.reason)).toEqual(['access_revoked']);
  });
});
