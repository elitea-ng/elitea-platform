import { afterEach, beforeEach, expect, it } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from '@/test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { attachMessageTraces } from './messageTraces';

const path = '/api/v2/elitea_core/message_traces/prompt_lib/00000002-0000-4000-8001-000000000000/00000543-0000-4000-8001-000000000000';
beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

it('preserves the message envelope and scopes paginated light traces to loaded messages', async () => {
  const offsets: string[] = [];
  server.use(http.get(path, ({ request }) => {
    const query = new URL(request.url).searchParams;
    expect(query.get('message_group_ids')).toBe('00005820-0000-4000-8001-000000000000');
    offsets.push(query.get('offset') ?? '');
    const rows = query.get('offset') === '0'
      ? Array.from({ length: 500 }, (_, id) => ({ id, message_group_id: '00005820-0000-4000-8001-000000000000', kind: 'tool_call', tool_name: 'get_issues', is_error: false }))
      : [{ id: '00000501-0000-4000-8001-000000000000', message_group_id: '00005820-0000-4000-8001-000000000000', kind: 'tool_call', is_error: false }, { id: '00000502-0000-4000-8001-000000000000', message_group_id: '00000999-0000-4000-8001-000000000000', kind: 'tool_call', is_error: false }];
    return HttpResponse.json({ rows });
  }));
  const response = await attachMessageTraces({ items: [{ id: '00005820-0000-4000-8001-000000000000', content: 'answer' }], total: 1 }, '00000002-0000-4000-8001-000000000000', '00000543-0000-4000-8001-000000000000') as { items: { content: string; persisted_trace: { steps: unknown[] } }[]; total: number };
  expect(offsets).toEqual(['0', '500']);
  expect(response.total).toBe(1);
  expect(response.items[0]?.content).toBe('answer');
  expect(response.items[0]?.persisted_trace.steps).toHaveLength(501);
});

it('keeps messages readable and exposes a retryable trace read failure', async () => {
  server.use(http.get(path, () => HttpResponse.json({ error: 'unavailable' }, { status: 500 })));
  const response = await attachMessageTraces([{ id: '00005820-0000-4000-8001-000000000000', content: 'retained' }], '00000002-0000-4000-8001-000000000000', '00000543-0000-4000-8001-000000000000') as { content: string; persisted_trace: { failed: boolean } }[];
  expect(response[0]?.content).toBe('retained');
  expect(response[0]?.persisted_trace.failed).toBe(true);
});


it('uses the conversation id of the message page, not the uuid of the chat route', async () => {
  let calls = 0;
  server.use(http.get(path, () => {
    calls += 1;
    return HttpResponse.json({ rows: [{ id: '00000001-0000-4000-8001-000000000000', message_group_id: '00005820-0000-4000-8001-000000000000', kind: 'thinking_step' }] });
  }));
  const response = await attachMessageTraces(
    { items: [{ id: '00005820-0000-4000-8001-000000000000', conversation_id: '00000543-0000-4000-8001-000000000000', content: 'answer' }] },
    '00000002-0000-4000-8001-000000000000', 'a0d73798-bbc4-4d68-ad22-60c5ad3c1068',
  ) as { items: { persisted_trace: { conversationId: string; failed: boolean } }[] };
  expect(calls).toBe(1);
  expect(response.items[0]?.persisted_trace).toMatchObject({ conversationId: '00000543-0000-4000-8001-000000000000', failed: false });
});

it('refuses trace enrichment for inconsistent conversation identities', async () => {
  const response = await attachMessageTraces(
    [{ id: '00005820-0000-4000-8001-000000000000', conversation_id: '00000543-0000-4000-8001-000000000000' }, { id: '00005821-0000-4000-8001-000000000000', conversation_id: '00000544-0000-4000-8001-000000000000' }], '00000002-0000-4000-8001-000000000000', '00000543-0000-4000-8001-000000000000',
  ) as { persisted_trace: { failed: boolean } }[];
  expect(response.every(row => row.persisted_trace.failed)).toBe(true);
});
