import { createApiClient } from '@/api/client';
import type { BaseFetch } from '@/api/middleware';
import { fetchUnseenCount, markAllSeen, notificationTitle } from '@/api/queries/notifications';
import { abortAll, inFlightCount } from '@/lib/abortRegistry';
import {
  isNotificationForProject,
  notificationsStreamUrl,
  openNotificationsStream,
} from '@/features/notifications/notificationStream';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { fakeStreamTransport } from '@/test/fakeStreamTransport';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const ORIGIN = 'https://ai.example.com';
const frame = (project: number) =>
  JSON.stringify({ id: gid(4), uuid: 'n-4', is_seen: false, project_id: gid(project), user_id: gid(2), meta: {}, created_at: 'x', updated_at: null, event_type: 'agent_finished' });

beforeEach(() => {
  __resetSessionForTests();
  abortAll();
  setSession({ hydrated: true, serverOrigin: ORIGIN, projectId: gid(7) });
  setCredential({ kind: 'pat', token: 't' });
  jest.spyOn(console, 'debug').mockImplementation(() => {});
});

afterEach(() => jest.restoreAllMocks());

describe('notifications stream', () => {
  it('builds the per-project stream URL', () => {
    expect(notificationsStreamUrl(ORIGIN, gid(7))).toBe(`${ORIGIN}/api/v2/notifications/events/prompt_lib/${gid(7)}`);
    expect(notificationsStreamUrl(ORIGIN, '7')).toBeNull();
    expect(notificationsStreamUrl('not a url', gid(7))).toBeNull();
  });

  it('accepts only valid notify frames for this project', () => {
    expect(isNotificationForProject({ id: '4', event: 'notifications_notify', data: frame(7) }, gid(7))).toBe(true);
    expect(isNotificationForProject({ id: '4', event: 'notifications_notify', data: frame(8) }, gid(7))).toBe(false);
    expect(isNotificationForProject({ id: '3', event: 'notifications_ready', data: '{"cursor":3}' }, gid(7))).toBe(false);
    expect(isNotificationForProject({ id: '4', event: 'notifications_notify', data: '{oops' }, gid(7))).toBe(false);
  });

  it('accepts a platform notification on any project bell (client contract 1.75, issue 2485)', () => {
    const platform = (extra: Record<string, unknown>) =>
      JSON.stringify({ id: gid(5), uuid: 'n-5', is_seen: false, project_id: null, user_id: gid(2), meta: {}, created_at: 'x', updated_at: null, event_type: 'personal_access_token_expiring', ...extra });
    expect(isNotificationForProject({ id: '5', event: 'notifications_notify', data: platform({ scope: 'platform' }) }, gid(7))).toBe(true);
    // A server before 1.75 sends no scope: a null project_id still reads as platform.
    expect(isNotificationForProject({ id: '5', event: 'notifications_notify', data: platform({}) }, gid(7))).toBe(true);
    // An unknown future scope is read by project_id, not refused.
    expect(isNotificationForProject({ id: '5', event: 'notifications_notify', data: platform({ scope: 'tenant' }) }, gid(7))).toBe(true);
    expect(isNotificationForProject({ id: '4', event: 'notifications_notify', data: JSON.stringify({ ...JSON.parse(frame(8)), scope: 'project' }) }, gid(7))).toBe(false);
    // An old numeric project id is no project of this bell.
    expect(isNotificationForProject({ id: '4', event: 'notifications_notify', data: JSON.stringify({ ...JSON.parse(frame(7)), project_id: 7 }) }, gid(7))).toBe(false);
  });

  it('starts at the high-water mark, refreshes on notify, resumes from the cursor and is project-scoped', async () => {
    const { transport, connections } = fakeStreamTransport();
    const onNotification = jest.fn();
    const stream = openNotificationsStream(ORIGIN, gid(7), onNotification, { transport, appState: null });
    await new Promise((r) => setTimeout(r, 0));
    expect(connections[0].headers['Last-Event-ID']).toBeUndefined();
    connections[0].push(`retry: 2000\nid: 3\nevent: notifications_ready\ndata: {"cursor":3}\n\n`);
    connections[0].push(`id: 4\nevent: notifications_notify\ndata: ${frame(7)}\n\n`);
    await new Promise((r) => setTimeout(r, 0));
    expect(onNotification).toHaveBeenCalledTimes(1);
    expect(stream?.lastEventId).toBe('4');
    expect(inFlightCount()).toBe(1);
    stream?.close();
  });
});

describe('notifications REST', () => {
  it('asks only for the unseen total and marks all as seen', async () => {
    const calls: { url: string; method: string; body: string }[] = [];
    const fetch: BaseFetch = async (input) => {
      calls.push({ url: input.url, method: input.method, body: input.method === 'PUT' ? await input.clone().text() : '' });
      const body = input.method === 'PUT' ? { updated: 2 } : { total: 5 };
      return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } });
    };
    const client = createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch });
    await expect(fetchUnseenCount(gid(7), client)).resolves.toBe(5);
    expect(calls[0].url).toBe(`${ORIGIN}/api/v2/notifications/notifications/prompt_lib/${gid(7)}?only_new=true&only_total=true`);
    await expect(markAllSeen(gid(7), client)).resolves.toBe(2);
    expect(JSON.parse(calls[1].body)).toEqual({ ids: 'all', is_seen: true });
  });

  it('labels event types', () => {
    expect(notificationTitle('agent_finished')).toBe('Agent finished');
    expect(notificationTitle('')).toBe('Notification');
  });
});
