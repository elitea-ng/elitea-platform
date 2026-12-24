import { createApiClient } from '@/api/client';
import type { BaseFetch } from '@/api/middleware';
import { FLOOR_FOLLOW_MS, STREAMING_POLL_MS, conversationPollInterval, fetchConversation, hasStreamingGroup, isConversationRef } from '@/api/queries/conversation';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const ORIGIN = 'https://ai.example.com';

describe('conversation read', () => {
  beforeEach(() => {
    __resetSessionForTests();
    setSession({ hydrated: true, serverOrigin: ORIGIN, projectId: gid(7) });
    setCredential({ kind: 'pat', token: 't' });
  });

  it('accepts a GUID as the route reference, and no number', () => {
    expect(isConversationRef(gid(42))).toBe(true);
    expect(isConversationRef('3f1c2a9e-7b4d-4c8e-9a10-5d6e7f809a1b')).toBe(true);
    for (const bad of ['', '42', 0, '0', '-1', '1.5', '../x', `${gid(42)}/../../admin`, 'abc', undefined]) {
      expect(isConversationRef(bad)).toBe(false);
    }
  });

  it('requests the latest 50 message groups', async () => {
    const urls: string[] = [];
    const fetch: BaseFetch = async (input) => {
      urls.push(input.url);
      return new Response(JSON.stringify({ id: gid(42), project_id: gid(7), name: 'n', created_at: '', updated_at: '' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    };
    const client = createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch });
    await expect(fetchConversation(gid(7), gid(42), client)).resolves.toMatchObject({ id: gid(42) });
    expect(urls[0]).toBe(`${ORIGIN}/api/v2/elitea_core/conversation/prompt_lib/${gid(7)}/${gid(42)}?messages_limit=50&sort_order=desc`);
    await expect(fetchConversation(gid(7), '../x', client)).rejects.toThrow('invalid conversation id');
    await expect(fetchConversation(gid(7), '42', client)).rejects.toThrow('invalid conversation id');
  });

  it('detects a group still being written', () => {
    expect(hasStreamingGroup(undefined)).toBe(false);
    expect(
      hasStreamingGroup({ message_groups: [{ is_streaming: true }] } as never),
    ).toBe(true);
  });
});

describe('conversationPollInterval (ADR-0050 7c)', () => {
  const at = Date.parse('2026-11-08T12:00:00Z');
  const agents = [{ entity_name: 'application' }, { entity_name: 'application' }];
  it('polls while a turn streams', () => {
    expect(conversationPollInterval({ message_groups: [{ is_streaming: true }] } as never, at)).toBe(STREAMING_POLL_MS);
  });
  it('keeps reading a multi-agent conversation briefly after its last answer', () => {
    const detail = { participants: agents, message_groups: [{ created_at: '2026-11-08T11:59:50Z' }] } as never;
    expect(conversationPollInterval(detail, at)).toBe(STREAMING_POLL_MS);
    expect(conversationPollInterval(detail, at + FLOOR_FOLLOW_MS)).toBe(false);
  });
  it('does not poll a one-agent conversation', () => {
    const detail = { participants: agents.slice(1), message_groups: [{ created_at: '2026-11-08T11:59:59Z' }] } as never;
    expect(conversationPollInterval(detail, at)).toBe(false);
  });
});
