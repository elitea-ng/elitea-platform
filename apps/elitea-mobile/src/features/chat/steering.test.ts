import type { components } from '@/api/generated/elitea.gen';
import { createApiClient } from '@/api/client';
import type { BaseFetch } from '@/api/middleware';
import { prepareTurn } from '@/api/queries/sendMessage';
import { editSteering, handOffSteering, listSteering, queueSteering, removeSteering } from '@/api/queries/steering';
import { parseFrame } from '@/features/chat/frames';
import { steeringRows } from '@/features/chat/SteeringRows';
import { TurnController, type SteeringOffer } from '@/features/chat/turnController';
import { steerOutcomeText } from '@/features/chat/useTurn';
import { steeringWaitText } from '@/features/chat/useSteeringWaitText';
import { abortAll } from '@/lib/abortRegistry';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN } from '@/test/fakeServer';
import { fakeStreamTransport } from '@/test/fakeStreamTransport';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('expo-crypto', () => ({ randomUUID: jest.fn(() => '3F1C2A9E-7B4D-4C8E-9A10-5D6E7F809A1B') }));

type SteeringMessage = components['schemas']['SteeringMessage'];
// `retry_after_ms` is typed here until the generated `SteeringError` has it.
type SteeringError = components['schemas']['SteeringError'] & { retry_after_ms?: number };

const P = gid(7);
const CONV = '9bb96505-d0fb-4473-be67-4884de5047d3';
// The `SteeringMessage` example of services/elitea-main/api/openapi/v2.yaml.
const EXAMPLE: SteeringMessage = {
  id: '7f0c3c9a-2d4e-4b8f-9a51-0d6c2f1e8b11',
  response_message_id: '3b9d2a40-7c55-4e1a-8f0b-6a2c9e4d1f20',
  author_id: gid(1),
  content: 'Skip the tests for now and only fix the build.',
  state: 'pending',
  revision: 1,
  queue_order: 41,
  created_at: '2026-10-26T10:15:02Z',
  updated_at: '2026-10-26T10:15:02Z',
  injected_at: null,
  message_id: null,
};
const ANSWER = EXAMPLE.response_message_id;
// The handOffChatExecutionSteering example of v2.yaml: the same message, now `handed_off`.
const HANDED: SteeringMessage = { ...EXAMPLE, state: 'handed_off', updated_at: '2026-10-26T10:15:40Z' };
// The 429 `rate_limited` example of v2.yaml.
const RATE_LIMITED: SteeringError = { error: 'rate_limited', message: 'Too many steering messages. Retry after the interval in Retry-After.', retry_after_ms: 2000 };
const ROUTE = `/api/v2/elitea_core/task/prompt_lib/${P}/${ANSWER}/steering`;
const HANDOFF = `${ROUTE}/handoff`;
// `randomUUID` is mocked: every new key and question id is this value.
const QID = '3f1c2a9e-7b4d-4c8e-9a10-5d6e7f809a1b';
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
const flush = async () => {
  for (let i = 0; i < 10; i++) await new Promise<void>((r) => setTimeout(r, 0));
};
const sse = (event: string, data: unknown, id: number) => `id: ${id}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`;

interface Seen {
  method: string;
  path: string;
  key: string | null;
  body: string | null;
}

/** A workspace that admits the send and answers the steering routes from `steering`. */
function workspace(steering: (method: string, path: string) => Response) {
  const seen: Seen[] = [];
  const fetch: BaseFetch = async (input) => {
    const path = new URL(input.url).pathname;
    const body = input.method === 'GET' ? null : await input.clone().text();
    seen.push({ method: input.method, path, key: input.headers.get('Idempotency-Key'), body });
    if (path.startsWith(ROUTE)) return steering(input.method, path);
    return json({ execution_id: 'e1', events_url: `/api/v2/executions/${P}/e1/events`, response_message_id: ANSWER, created: true });
  };
  return { client: createApiClient({ origin: FAKE_ORIGIN, auth: { kind: 'session' }, fetch }), seen };
}

function controller(steering: (method: string, path: string) => Response, sleep: (ms: number) => Promise<void> = async () => {}) {
  const { client, seen } = workspace(steering);
  const stream = fakeStreamTransport();
  const onLeftover = jest.fn();
  const onSteeringOffer = jest.fn<void, [SteeringOffer]>();
  const c = new TurnController(
    prepareTurn({ projectId: P, conversationUuid: CONV, participantId: gid(3), userInput: 'build it', questionId: QID }),
    { client, transport: stream.transport, appState: null, sleep, random: () => 0.5, onSettle: async () => {}, onLeftover, onSteeringOffer },
  );
  return { c, stream, seen, onLeftover, onSteeringOffer };
}

beforeEach(() => {
  __resetSessionForTests();
  abortAll();
  setSession({ hydrated: true, serverOrigin: FAKE_ORIGIN, projectId: P });
  setCredential({ kind: 'pat', token: 't' });
  jest.spyOn(console, 'warn').mockImplementation(() => {});
  jest.spyOn(console, 'info').mockImplementation(() => {});
  jest.spyOn(console, 'debug').mockImplementation(() => {});
});
afterEach(() => jest.restoreAllMocks());

describe('steering calls (client contract 1.27)', () => {
  it('POST sends the Idempotency-Key and the content; refusals answer their error code', async () => {
    const answers = [json(EXAMPLE, 202), json({ error: 'turn_not_running' }, 409), json({ error: 'rate_limited' }, 429)];
    const { client, seen } = workspace(() => answers.shift()!);
    await expect(queueSteering(P, ANSWER, EXAMPLE.content, 'key-1', client)).resolves.toMatchObject({ ok: true, item: { id: EXAMPLE.id, state: 'pending' } });
    await expect(queueSteering(P, ANSWER, 'x', 'key-2', client)).resolves.toEqual({ ok: false, code: 'turn_not_running', status: 409 });
    await expect(queueSteering(P, ANSWER, 'y', 'key-3', client)).resolves.toEqual({ ok: false, code: 'rate_limited', status: 429, retryAfterMs: 2000 });
    expect(seen[0]).toMatchObject({ method: 'POST', path: ROUTE, key: 'key-1', body: JSON.stringify({ content: EXAMPLE.content }) });
  });

  it('429 rate_limited: retryAfterMs is the body retry_after_ms, else Retry-After, else 2 s', async () => {
    const limited = (body: SteeringError, headers: Record<string, string> = {}) =>
      new Response(JSON.stringify(body), { status: 429, headers: { 'Content-Type': 'application/json', ...headers } });
    const answers = [limited({ ...RATE_LIMITED, retry_after_ms: 3500 }, { 'Retry-After': '9' }), limited({ error: 'rate_limited' }, { 'Retry-After': '4' }), limited({ error: 'rate_limited' })];
    const { client } = workspace(() => answers.shift()!);
    await expect(queueSteering(P, ANSWER, 'a', 'k', client)).resolves.toMatchObject({ code: 'rate_limited', retryAfterMs: 3500 });
    await expect(queueSteering(P, ANSWER, 'a', 'k', client)).resolves.toMatchObject({ code: 'rate_limited', retryAfterMs: 4000 });
    await expect(queueSteering(P, ANSWER, 'a', 'k', client)).resolves.toMatchObject({ code: 'rate_limited', retryAfterMs: 2000 });
  });

  it('GET reads the list; PATCH and DELETE address one message', async () => {
    const { client, seen } = workspace((method) =>
      method === 'GET'
        ? json({ items: [{ ...EXAMPLE, state: 'injected', message_id: '9a1e6b02-55c3-4d7e-b0f4-2e8c7d6a3b90' }] })
        : method === 'PATCH'
          ? json({ ...EXAMPLE, content: 'Fix the build first, then run the unit tests.', revision: 2 })
          : new Response(null, { status: 204 }),
    );
    await expect(listSteering(P, ANSWER, client)).resolves.toMatchObject([{ state: 'injected', messageId: '9a1e6b02-55c3-4d7e-b0f4-2e8c7d6a3b90' }]);
    await expect(editSteering(P, ANSWER, EXAMPLE.id, 'new', client)).resolves.toMatchObject({ ok: true, item: { revision: 2 } });
    await expect(removeSteering(P, ANSWER, EXAMPLE.id, client)).resolves.toEqual({ ok: true, item: undefined });
    expect(seen.map((s) => `${s.method} ${s.path}`)).toEqual([`GET ${ROUTE}`, `PATCH ${ROUTE}/${EXAMPLE.id}`, `DELETE ${ROUTE}/${EXAMPLE.id}`]);
  });

  it('the hand-off POST sends the Idempotency-Key and the question_id of the next send, and answers the handed_off messages', async () => {
    const { client, seen } = workspace(() => json({ items: [HANDED] }));
    // The question id is the handOffChatExecutionSteering request example of v2.yaml.
    const handoff = { key: 'key-h', questionId: '5c2e8f1a-3b7d-4e9c-a0f6-1d8b2c4e6a90' };
    await expect(handOffSteering(P, ANSWER, handoff, client)).resolves.toMatchObject([{ id: EXAMPLE.id, state: 'handed_off', content: EXAMPLE.content }]);
    expect(seen[0]).toMatchObject({ method: 'POST', path: HANDOFF, key: 'key-h', body: JSON.stringify({ question_id: handoff.questionId }) });
  });

  it('refuses an answer id that is not a uuid before any request', async () => {
    const { client, seen } = workspace(() => json({}));
    await expect(queueSteering(P, 'resp-1', 'x', 'k', client)).resolves.toMatchObject({ ok: false });
    expect(seen).toHaveLength(0);
  });
});

describe('steer frames', () => {
  it('folds steer.queued / steer.injected / steer.dropped; a dropped message is removed', () => {
    expect(parseFrame({ event: 'steer.queued', data: JSON.stringify(EXAMPLE), id: '1' })).toMatchObject({ kind: 'steer', item: { state: 'pending' } });
    expect(parseFrame({ event: 'steer.dropped', data: JSON.stringify({ ...EXAMPLE, reason: 'removed' }), id: '2' })).toMatchObject({
      kind: 'steer',
      item: { state: 'removed' },
    });
    expect(parseFrame({ event: 'steer.injected', data: '{}', id: '3' })).toEqual({ kind: 'invalid', event: 'steer.injected' });
  });

  it('draws pending and delivered messages, and hides a delivered one the transcript holds', () => {
    const base = { responseMessageId: ANSWER, authorId: gid(1), revision: 1, queueOrder: null };
    const rows = steeringRows(
      [
        { ...base, id: 'p', content: 'a', state: 'pending', messageId: null },
        { ...base, id: 'i', content: 'b', state: 'injected', messageId: 'm-i' },
        { ...base, id: 't', content: 'c', state: 'turn_ended', messageId: null },
        { ...base, id: 'h', content: 'd', state: 'handed_off', messageId: null },
      ],
      new Set(['m-i']),
    );
    expect(rows.map((r) => r.id)).toEqual(['p']);
  });
});

describe('TurnController steering', () => {
  async function streaming(steering: (method: string, path: string) => Response, sleep?: (ms: number) => Promise<void>) {
    const t = controller(steering, sleep);
    void t.c.start();
    await flush();
    expect(t.c.canSteer).toBe(true);
    return t;
  }

  it('queues against the running answer, folds the frames, hands off the unread own messages and sends ONLY what the hand-off returned', async () => {
    const second = { ...EXAMPLE, id: '0d4b5f8e-1c2a-4e3b-9f00-112233445566', content: 'And keep the logs.' };
    const posted = [json(EXAMPLE, 202), json(second, 202)];
    const { c, stream, seen, onLeftover } = await streaming((method, path) => {
      if (path === HANDOFF) return json({ items: [{ ...second, state: 'handed_off' }, { ...HANDED, id: '5e6f7a8b-9c0d-4e1f-a2b3-c4d5e6f7a8b9', content: 'From the other phone.' }] });
      if (method === 'POST') return posted.shift()!;
      if (method === 'GET') return json({ items: [{ ...EXAMPLE, state: 'injected', message_id: '9a1e6b02-55c3-4d7e-b0f4-2e8c7d6a3b90' }, { ...second, state: 'turn_ended' }] });
      return new Response(null, { status: 204 });
    });
    await expect(c.steer(EXAMPLE.content)).resolves.toBe('queued');
    await expect(c.steer(second.content)).resolves.toBe('queued');
    expect(seen.filter((s) => s.method === 'POST' && s.path === ROUTE).map((s) => s.key)).toEqual([
      '3f1c2a9e-7b4d-4c8e-9a10-5d6e7f809a1b',
      '3f1c2a9e-7b4d-4c8e-9a10-5d6e7f809a1b',
    ]);
    expect(c.getSnapshot().ownSteering).toEqual([EXAMPLE.id, second.id]);
    stream.connections[0].push(sse('steer.injected', { ...EXAMPLE, state: 'injected', message_id: '9a1e6b02-55c3-4d7e-b0f4-2e8c7d6a3b90' }, 1));
    await flush();
    expect(c.getSnapshot().turn.steering.map((s) => s.state)).toEqual(['injected', 'pending']);
    stream.connections[0].push(sse('execution.node_event', { type: 'agent_response', content: 'done', response_metadata: { finish_reason: 'stop' } }, 2));
    await flush();
    expect(seen.filter((s) => s.path === HANDOFF).map((s) => s.key)).toEqual(['3f1c2a9e-7b4d-4c8e-9a10-5d6e7f809a1b']);
    expect(onLeftover).toHaveBeenCalledTimes(1);
    // The send uses the question id that the hand-off named.
    expect(seen.find((s) => s.path === HANDOFF)?.body).toBe(JSON.stringify({ question_id: QID }));
    expect(onLeftover).toHaveBeenCalledWith('And keep the logs.\n\nFrom the other phone.', QID);
    expect(seen.filter((s) => s.method === 'DELETE')).toEqual([]);
    expect(c.getSnapshot().ownSteering).toEqual([]);
  });

  it('sends nothing when the hand-off answers an empty list (the server took the messages first)', async () => {
    const { c, stream, seen, onLeftover } = await streaming((method, path) => {
      if (path === HANDOFF) return json({ items: [] });
      if (method === 'POST') return json(EXAMPLE, 202);
      return json({ items: [{ ...EXAMPLE, state: 'turn_ended' }] });
    });
    await expect(c.steer(EXAMPLE.content)).resolves.toBe('queued');
    stream.connections[0].push(sse('execution.node_event', { type: 'pipeline_finish', content: 'done' }, 1));
    await flush();
    expect(seen.filter((s) => s.path === HANDOFF)).toHaveLength(1);
    expect(onLeftover).not.toHaveBeenCalled();
    expect(c.getSnapshot().ownSteering).toEqual([]);
  });

  it('a failed hand-off goes again with the SAME Idempotency-Key, and the text is sent one time', async () => {
    const handOffs = [json({ error: 'steering_invalid' }, 502), json({ items: [HANDED] })];
    const waits: number[] = [];
    const { c, stream, seen, onLeftover } = await streaming(
      (method, path) => {
        if (path === HANDOFF) return handOffs.shift()!;
        if (method === 'POST') return json(EXAMPLE, 202);
        return json({ items: [{ ...EXAMPLE, state: 'turn_ended' }] });
      },
      async (ms) => {
        waits.push(ms);
      },
    );
    await expect(c.steer(EXAMPLE.content)).resolves.toBe('queued');
    stream.connections[0].push(sse('execution.node_event', { type: 'pipeline_finish', content: 'done' }, 1));
    await flush();
    const keys = seen.filter((s) => s.path === HANDOFF).map((s) => s.key);
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
    expect(waits).toEqual([500]);
    expect(onLeftover).toHaveBeenCalledTimes(1);
    expect(onLeftover).toHaveBeenCalledWith(EXAMPLE.content, QID);
  });

  it('reads the list again while an own message is still pending, then hands it off', async () => {
    const lists = [json({ items: [EXAMPLE] }), json({ items: [{ ...EXAMPLE, state: 'turn_ended' }] })];
    const waits: number[] = [];
    const { c, stream, onLeftover } = await streaming(
      (method, path) => {
        if (path === HANDOFF) return json({ items: [HANDED] });
        if (method === 'POST') return json(EXAMPLE, 202);
        return lists.shift() ?? json({ items: [] });
      },
      async (ms) => {
        waits.push(ms);
      },
    );
    await expect(c.steer(EXAMPLE.content)).resolves.toBe('queued');
    stream.connections[0].push(sse('execution.node_event', { type: 'pipeline_finish', content: 'done' }, 1));
    await flush();
    expect(waits).toEqual([1500]);
    expect(onLeftover).toHaveBeenCalledWith(EXAMPLE.content, QID);
  });

  describe('a turn that was stopped or that failed is not continued: its texts are offered', () => {
    const steering = (method: string, path: string) => {
      if (path === HANDOFF) return json({ items: [HANDED] });
      if (method === 'POST') return json(EXAMPLE, 202);
      return json({ items: [{ ...EXAMPLE, state: 'turn_ended' }] });
    };

    it('stopped: offers the text and does not hand it off; Send hands off with a question id and sends with it', async () => {
      const { c, stream, seen, onLeftover, onSteeringOffer } = await streaming(steering);
      await expect(c.steer(EXAMPLE.content)).resolves.toBe('queued');
      stream.connections[0].push(sse('execution.failed', { code: 'CANCELLED', safe_message: 'Stopped.', retryable: false }, 1));
      await flush();
      expect(onSteeringOffer).toHaveBeenCalledTimes(1);
      expect(onSteeringOffer.mock.calls[0][0].text).toBe(EXAMPLE.content);
      expect(seen.filter((s) => s.path === HANDOFF)).toEqual([]);
      expect(onLeftover).not.toHaveBeenCalled();
      await expect(onSteeringOffer.mock.calls[0][0].send()).resolves.toBeNull();
      expect(seen.filter((s) => s.path === HANDOFF).map((s) => s.body)).toEqual([JSON.stringify({ question_id: QID })]);
      expect(onLeftover).toHaveBeenCalledWith(EXAMPLE.content, QID);
    });

    it('failed: offers the text; a failed Send keeps the keys, and the next Send uses the same ones', async () => {
      const handOffs = [json({ error: 'steering_invalid' }, 502), json({ error: 'steering_invalid' }, 502), json({ error: 'steering_invalid' }, 502), json({ items: [HANDED] })];
      const { c, stream, seen, onLeftover, onSteeringOffer } = await streaming((method, path) => (path === HANDOFF ? handOffs.shift()! : steering(method, path)));
      await expect(c.steer(EXAMPLE.content)).resolves.toBe('queued');
      stream.connections[0].push(sse('execution.failed', { code: 'DEADLINE_EXCEEDED', safe_message: 'The execution deadline was exceeded.', retryable: true }, 1));
      await flush();
      const offer = onSteeringOffer.mock.calls[0][0];
      await expect(offer.send()).resolves.toMatch(/could not be sent/);
      expect(onLeftover).not.toHaveBeenCalled();
      await expect(offer.send()).resolves.toBeNull();
      const calls = seen.filter((s) => s.path === HANDOFF);
      expect(new Set(calls.map((s) => `${s.key} ${s.body}`)).size).toBe(1);
      expect(onLeftover).toHaveBeenCalledWith(EXAMPLE.content, QID);
    });
  });

  it('steering_not_supported: the text is not sent and steering stops for this turn', async () => {
    const { c } = await streaming(() => json({ error: 'steering_not_supported' }, 409));
    await expect(c.steer('hello')).resolves.toBe('not_supported');
    expect(c.canSteer).toBe(false);
    expect(steerOutcomeText('not_supported')).toMatch(/can't read new messages/);
    c.detach();
  });

  it('turn_not_running: the text goes as the next message when the turn ends', async () => {
    const { c, stream, onLeftover } = await streaming((method) => (method === 'POST' ? json({ error: 'turn_not_running' }, 409) : json({ items: [] })));
    await expect(c.steer('too late')).resolves.toBe('after_turn');
    expect(onLeftover).not.toHaveBeenCalled();
    stream.connections[0].push(sse('execution.node_event', { type: 'pipeline_finish', content: 'done' }, 1));
    await flush();
    expect(onLeftover).toHaveBeenCalledWith('too late');
  });

  it('steering_queue_full keeps the text with the user', async () => {
    const { c } = await streaming(() => json({ error: 'steering_queue_full' }, 409));
    await expect(c.steer('one more')).resolves.toBe('queue_full');
    expect(steerOutcomeText('queue_full')).toMatch(/most waiting messages/);
    c.detach();
  });

  it('rate_limited: waits retry_after_ms, shows the wait, then sends again with the SAME Idempotency-Key', async () => {
    const posted = [json({ ...RATE_LIMITED, retry_after_ms: 3000 }, 429), json(EXAMPLE, 202)];
    const waits: number[] = [];
    let shownAt: number | null | undefined;
    const t = await streaming(
      (method) => (method === 'POST' ? posted.shift()! : json({ items: [] })),
      async (ms) => {
        waits.push(ms);
        shownAt = t.c.getSnapshot().steeringRetryAt;
      },
    );
    const before = Date.now();
    await expect(t.c.steer(EXAMPLE.content)).resolves.toBe('queued');
    expect(waits).toEqual([3000]);
    expect(shownAt).toBeGreaterThanOrEqual(before + 3000);
    expect(t.c.getSnapshot().steeringRetryAt).toBeNull();
    const keys = t.seen.filter((s) => s.method === 'POST' && s.path === ROUTE).map((s) => s.key);
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
    expect(t.c.getSnapshot().ownSteering).toEqual([EXAMPLE.id]);
    t.c.detach();
  });

  it('rate_limited after every retry: the text stays with the user, and each try used the same key', async () => {
    const t = await streaming((method) => (method === 'POST' ? json({ error: 'rate_limited' }, 429) : json({ items: [] })));
    await expect(t.c.steer('busy')).resolves.toBe('rate_limited');
    const keys = t.seen.filter((s) => s.method === 'POST' && s.path === ROUTE).map((s) => s.key);
    expect(keys).toHaveLength(4);
    expect(new Set(keys).size).toBe(1);
    expect(steerOutcomeText('rate_limited')).toMatch(/Too many messages/);
    t.c.detach();
  });

  describe('carry-over: a newer message came before the hand-off', () => {
    // The server moved the leftover message to the author's newer answer: the same id, revision + 1.
    const NEWER = '9e8d7c6b-5a49-4382-9170-6f5e4d3c2b1a';
    const NEWER_ROUTE = `/api/v2/elitea_core/task/prompt_lib/${P}/${NEWER}/steering`;
    const carried = (state: SteeringMessage['state']): SteeringMessage => ({ ...EXAMPLE, response_message_id: NEWER, revision: EXAMPLE.revision + 1, state });

    /** The newer turn of the same conversation: its answer is NEWER. */
    async function newerTurn(steering: (method: string, path: string) => Response) {
      const seen: Seen[] = [];
      const fetch: BaseFetch = async (input) => {
        const path = new URL(input.url).pathname;
        seen.push({ method: input.method, path, key: input.headers.get('Idempotency-Key'), body: null });
        if (path.startsWith(NEWER_ROUTE)) return steering(input.method, path);
        return json({ execution_id: 'e2', events_url: `/api/v2/executions/${P}/e2/events`, response_message_id: NEWER, created: true });
      };
      const stream = fakeStreamTransport();
      const onLeftover = jest.fn();
      const c = new TurnController(
        prepareTurn({ projectId: P, conversationUuid: CONV, participantId: gid(3), userInput: 'and now the docs', questionId: '5b1c2a9e-7b4d-4c8e-9a10-5d6e7f809a1c' }),
        { client: createApiClient({ origin: FAKE_ORIGIN, auth: { kind: 'session' }, fetch }), transport: stream.transport, appState: null, sleep: async () => {}, random: () => 0.5, onSettle: async () => {}, onLeftover },
      );
      void c.start();
      await flush();
      return { c, stream, seen, onLeftover };
    }

    it('the newer turn takes the message as this device\'s own and hands it off; the older turn does not', async () => {
      // The older turn: its list no longer holds the message, so its end-of-turn rule sends nothing.
      const older = await streaming((method) => (method === 'POST' ? json(EXAMPLE, 202) : json({ items: [] })));
      await expect(older.c.steer(EXAMPLE.content)).resolves.toBe('queued');
      older.stream.connections[0].push(sse('execution.node_event', { type: 'pipeline_finish', content: 'done' }, 1));
      await flush();
      expect(older.seen.filter((s) => s.path === HANDOFF)).toEqual([]);
      expect(older.onLeftover).not.toHaveBeenCalled();

      const newer = await newerTurn((method, path) => {
        if (path === `${NEWER_ROUTE}/handoff`) return json({ items: [carried('handed_off')] });
        return json({ items: [carried('turn_ended')] });
      });
      newer.stream.connections[0].push(sse('steer.queued', carried('pending'), 1));
      await flush();
      expect(newer.c.getSnapshot().ownSteering).toEqual([EXAMPLE.id]);
      expect(steeringRows(newer.c.getSnapshot().turn.steering, new Set()).map((s) => [s.id, s.state, s.revision])).toEqual([[EXAMPLE.id, 'pending', 2]]);
      newer.stream.connections[0].push(sse('execution.node_event', { type: 'pipeline_finish', content: 'done' }, 2));
      await flush();
      expect(newer.seen.filter((s) => s.path === `${NEWER_ROUTE}/handoff`)).toHaveLength(1);
      expect(newer.onLeftover).toHaveBeenCalledTimes(1);
      expect(newer.onLeftover).toHaveBeenCalledWith(EXAMPLE.content, QID);
    });

    it('the older turn still settling does not hand off a message that moved; a message of another device is not taken', async () => {
      let release: () => void = () => {};
      const waiting = new Promise<void>((resolve) => {
        release = resolve;
      });
      // The older list shows the message pending, so its rule waits and reads again.
      const lists = [json({ items: [EXAMPLE] }), json({ items: [{ ...EXAMPLE, state: 'turn_ended' }] })];
      const older = await streaming(
        (method, path) => (path === HANDOFF ? json({ items: [HANDED] }) : method === 'POST' ? json(EXAMPLE, 202) : (lists.shift() ?? json({ items: [] }))),
        () => waiting,
      );
      await expect(older.c.steer(EXAMPLE.content)).resolves.toBe('queued');
      older.stream.connections[0].push(sse('execution.node_event', { type: 'pipeline_finish', content: 'done' }, 1));
      await flush();

      const newer = await newerTurn(() => json({ items: [] }));
      newer.stream.connections[0].push(sse('steer.queued', carried('pending'), 1));
      newer.stream.connections[0].push(sse('steer.queued', { ...carried('pending'), id: '2c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f', content: 'From the other phone.' }, 2));
      await flush();
      expect(newer.c.getSnapshot().ownSteering).toEqual([EXAMPLE.id]);

      release();
      await flush();
      expect(older.seen.filter((s) => s.path === HANDOFF)).toEqual([]);
      expect(older.onLeftover).not.toHaveBeenCalled();
      newer.c.detach();
    });
  });

  it('the composer hint counts the wait down in whole seconds', () => {
    expect(steeringWaitText(10_000, 7_000)).toMatch(/send again in 3 s/);
    expect(steeringWaitText(10_000, 8_100)).toMatch(/send again in 2 s/);
    expect(steeringWaitText(10_000, 10_000)).toBeNull();
    expect(steeringWaitText(null, 0)).toBeNull();
  });
});
