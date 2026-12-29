/**
 * The web push service worker installed on a fake `self`: the push, click and
 * subscription-change logic (U3 contract §4).
 */
import { describe, expect, it, vi } from 'vitest';

import { installPushWorker, type PushWorkerScope } from './pushWorker';

const SCOPE = 'https://elitea.example/app/';

interface FakeClient {
  url: string;
  focused: boolean;
  focus: ReturnType<typeof vi.fn>;
  navigate: ReturnType<typeof vi.fn>;
}

type Listener = (event: Record<string, unknown>) => void;

function client(url: string, focused = false): FakeClient {
  const fake: FakeClient = { url, focused, focus: vi.fn(), navigate: vi.fn().mockResolvedValue(undefined) };
  fake.focus.mockResolvedValue(fake);
  return fake;
}

function worker(clients: FakeClient[] = [], href = `${SCOPE}push-sw.js?api=%2Fapi%2Fv2&project=00000007-0000-4000-8001-000000000000`) {
  const listeners = new Map<string, Listener>();
  const fake = {
    location: { href },
    addEventListener: (type: string, listener: Listener) => listeners.set(type, listener),
    skipWaiting: vi.fn(),
    fetch: vi.fn().mockResolvedValue({ ok: true }),
    clients: {
      matchAll: vi.fn().mockResolvedValue(clients),
      openWindow: vi.fn().mockResolvedValue(null),
      claim: vi.fn().mockResolvedValue(undefined),
    },
    registration: {
      scope: SCOPE,
      showNotification: vi.fn().mockResolvedValue(undefined),
      pushManager: { subscribe: vi.fn() },
    },
  };
  installPushWorker(fake as unknown as PushWorkerScope, 'Machina');
  const fire = async (type: string, event: Record<string, unknown>): Promise<void> => {
    let work: Promise<unknown> = Promise.resolve();
    listeners.get(type)?.({ ...event, waitUntil: (promise: Promise<unknown>) => (work = promise) });
    await work;
  };
  const push = (payload: unknown) => fire('push', { data: { json: () => payload } });
  return { fake, fire, push };
}

describe('push worker: push', () => {
  it.each([
    ['completed', 'Run finished', 'A run is done.'],
    ['failed', 'Run failed', 'A run stopped with an error.'],
    ['refused', 'Run refused', 'A run was refused by policy or permissions.'],
    ['waiting', 'Run needs you', 'A run waits for your answer.'],
    ['limit_reached', 'Run stopped at its limit', 'A run reached its chain limit.'],
  ])('run_finished %s shows "%s"', async (outcome, title, body) => {
    const { fake, push } = worker();
    await push({ type: 'run_finished', notification_id: '00000123-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000', conversation_uuid: 'c-1', outcome });
    expect(fake.registration.showNotification).toHaveBeenCalledWith(title, {
      body,
      tag: 'elitea-00000123-0000-4000-8001-000000000000',
      data: { url: `${SCOPE}00000001-0000-4000-8001-000000000000/chat/c-1` },
    });
  });

  it.each(['toString', 'constructor', '__proto__'])('SEC-FU359-04: ignores prototype key %s as run_finished outcome', async (outcome) => {
    const { fake, push } = worker();
    await push({ type: 'run_finished', notification_id: '00000124-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000', conversation_uuid: 'c-1', outcome });
    expect(fake.registration.showNotification).toHaveBeenCalledWith('Run finished', {
      body: 'A run is done.',
      tag: 'elitea-00000124-0000-4000-8001-000000000000',
      data: { url: `${SCOPE}00000001-0000-4000-8001-000000000000/chat/c-1` },
    });
  });

  it('shows "Run needs you" for an approval request', async () => {
    const { fake, push } = worker();
    await push({ type: 'agent_approval_required', notification_id: '00000005-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000', conversation_uuid: 'c-2' });
    expect(fake.registration.showNotification).toHaveBeenCalledWith('Run needs you', expect.objectContaining({ body: 'A run waits for your answer.', tag: 'elitea-00000005-0000-4000-8001-000000000000' }));
  });

  it('opens no chat for a push that names its project by an old number', async () => {
    const { fake, push } = worker();
    await push({ type: 'run_finished', notification_id: '00000125-0000-4000-8001-000000000000', project_id: 1, conversation_uuid: 'c-1', outcome: 'completed' });
    expect(fake.registration.showNotification).toHaveBeenCalledWith('Run finished', expect.objectContaining({ data: { url: SCOPE } }));
  });

  it('shows nothing while a focused window shows that conversation', async () => {
    for (const url of [`${SCOPE}chat/c-1`, `${SCOPE}00000001-0000-4000-8001-000000000000/chat/c-1`]) {
      const { fake, push } = worker([client(url, true)]);
      await push({ type: 'run_finished', notification_id: '00000001-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000', conversation_uuid: 'c-1', outcome: 'completed' });
      expect(fake.registration.showNotification).not.toHaveBeenCalled();
    }
  });

  it('still shows it when that window is not focused, or shows another conversation', async () => {
    const { fake, push } = worker([client(`${SCOPE}chat/c-1`, false), client(`${SCOPE}chat/c-9`, true)]);
    await push({ type: 'run_finished', notification_id: '00000001-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000', conversation_uuid: 'c-1', outcome: 'completed' });
    expect(fake.registration.showNotification).toHaveBeenCalledTimes(1);
  });

  it('shows the generic text for an unknown type, a payload that is not JSON and an empty push, and never fetches content', async () => {
    const { fake, push, fire } = worker();
    await push({ type: 'something_else', title: 'secret' });
    await fire('push', {
      data: {
        json: () => {
          throw new SyntaxError('not json');
        },
      },
    });
    await fire('push', { data: null });
    expect(fake.registration.showNotification).toHaveBeenCalledTimes(3);
    for (const call of vi.mocked(fake.registration.showNotification).mock.calls) {
      expect(call[0]).toBe('Machina');
      expect(call[1]).toEqual(expect.objectContaining({ body: 'There is new activity.', data: { url: SCOPE } }));
    }
    expect(fake.fetch).not.toHaveBeenCalled();
  });

  it('shows the title of a security signal and opens its link', async () => {
    const { fake, push } = worker();
    await push({ title: 'Critical security signal', severity: 'critical', link: '/settings/notifications?notification=00000041-0000-4000-8001-000000000000' });
    expect(fake.registration.showNotification).toHaveBeenCalledWith('Critical security signal', {
      body: 'Open your notifications to see it.',
      tag: 'elitea-security-signal-00000041-0000-4000-8001-000000000000',
      data: { url: `${SCOPE}settings/notifications?notification=00000041-0000-4000-8001-000000000000` },
    });
  });

  it('opens the new address of the page as it is, and the old one the server still sends', async () => {
    const { fake, push } = worker();
    await push({ title: 'Critical security signal', severity: 'critical', link: '/notifications?notification=00000041-0000-4000-8001-000000000000' });
    expect(fake.registration.showNotification).toHaveBeenCalledWith('Critical security signal', expect.objectContaining({
      data: { url: `${SCOPE}notifications?notification=00000041-0000-4000-8001-000000000000` },
    }));
  });

  it('never shows a security signal title or follows a link outside the fixed set', async () => {
    const { fake, push } = worker();
    await push({ title: 'Your password expired, sign in at evil.example', severity: 'high', link: 'https://evil.example/' });
    await push({ title: 'High security signal', severity: 'high', link: '/settings/notifications?notification=00000001-0000-4000-8001-000000000000&next=//evil.example' });
    const calls = vi.mocked(fake.registration.showNotification).mock.calls;
    expect(calls[0]).toEqual([
      'Security signal',
      { body: 'Open your notifications to see it.', tag: 'elitea-security-signal', data: { url: `${SCOPE}notifications` } },
    ]);
    expect(calls[1]?.[0]).toBe('High security signal');
    expect(calls[1]?.[1]).toEqual(expect.objectContaining({ data: { url: `${SCOPE}notifications` } }));
  });

  it('opens the app root when the payload has no conversation', async () => {
    const { fake, push } = worker();
    await push({ type: 'run_finished', notification_id: '00000002-0000-4000-8001-000000000000', outcome: 'completed' });
    expect(fake.registration.showNotification).toHaveBeenCalledWith('Run finished', expect.objectContaining({ data: { url: SCOPE } }));
  });
});

describe('push worker: notification click', () => {
  const notification = () => ({ close: vi.fn(), data: { url: `${SCOPE}00000001-0000-4000-8001-000000000000/chat/c-1` } });

  it('focuses an open app window and navigates it to the conversation', async () => {
    const open = client(`${SCOPE}agents`);
    const { fake, fire } = worker([client('https://other.example/'), open]);
    const clicked = notification();
    await fire('notificationclick', { notification: clicked });
    expect(clicked.close).toHaveBeenCalled();
    expect(open.focus).toHaveBeenCalled();
    expect(open.navigate).toHaveBeenCalledWith(`${SCOPE}00000001-0000-4000-8001-000000000000/chat/c-1`);
    expect(fake.clients.openWindow).not.toHaveBeenCalled();
  });

  it('opens a new window when no app window is open', async () => {
    const { fake, fire } = worker([]);
    await fire('notificationclick', { notification: notification() });
    expect(fake.clients.openWindow).toHaveBeenCalledWith(`${SCOPE}00000001-0000-4000-8001-000000000000/chat/c-1`);
  });

  it('opens a new window when the open one cannot be navigated', async () => {
    const open = client(`${SCOPE}chat`);
    open.navigate.mockRejectedValue(new TypeError('not controlled'));
    const { fake, fire } = worker([open]);
    await fire('notificationclick', { notification: notification() });
    expect(fake.clients.openWindow).toHaveBeenCalledWith(`${SCOPE}00000001-0000-4000-8001-000000000000/chat/c-1`);
  });
});

describe('push worker: pushsubscriptionchange', () => {
  const subscription = (endpoint: string) => ({ endpoint, options: { userVisibleOnly: true }, toJSON: () => ({ endpoint, keys: { p256dh: 'p', auth: 'a' } }) });

  it('subscribes again with the old options, posts the new endpoint and deletes the old one', async () => {
    const { fake, fire } = worker();
    fake.registration.pushManager.subscribe.mockResolvedValue(subscription('https://push.example/new'));
    await fire('pushsubscriptionchange', { oldSubscription: subscription('https://push.example/old') });
    expect(fake.registration.pushManager.subscribe).toHaveBeenCalledWith({ userVisibleOnly: true });
    const url = '/api/v2/notifications/push_subscriptions/prompt_lib/00000007-0000-4000-8001-000000000000';
    expect(fake.fetch.mock.calls).toEqual([
      [url, expect.objectContaining({ method: 'POST', credentials: 'include', body: JSON.stringify({ endpoint: 'https://push.example/new', keys: { p256dh: 'p', auth: 'a' } }) })],
      [url, expect.objectContaining({ method: 'DELETE', body: JSON.stringify({ endpoint: 'https://push.example/old' }) })],
    ]);
  });

  it('sends nothing when the worker was registered with an old project number', async () => {
    const { fake, fire } = worker([], `${SCOPE}push-sw.js?api=%2Fapi%2Fv2&project=7`);
    await fire('pushsubscriptionchange', { newSubscription: subscription('https://push.example/given') });
    expect(fake.fetch).not.toHaveBeenCalled();
  });

  it('uses the new subscription the browser hands over', async () => {
    const { fake, fire } = worker();
    await fire('pushsubscriptionchange', { newSubscription: subscription('https://push.example/given') });
    expect(fake.registration.pushManager.subscribe).not.toHaveBeenCalled();
    expect(fake.fetch).toHaveBeenCalledTimes(1);
  });
});
