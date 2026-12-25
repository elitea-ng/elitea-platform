import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook } from '@testing-library/react';
import { createElement, type ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { http, HttpResponse } from 'msw';

import { server } from '@/test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import {
  addParticipantIntoConversation,
  deleteParticipantFromConversation,
  updateParticipantLlmSettings,
  updateParticipantSettings,
  useDeleteParticipantMutation,
} from './participantApi';

const BASE = '/api/v2';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('addParticipantIntoConversation', () => {
  it('POSTs the participants array to elitea_core/participants/prompt_lib/{projectId}/{conversationId} and normalises the response', async () => {
    let capturedBody: unknown;
    server.use(
      http.post(`${BASE}/elitea_core/participants/prompt_lib/00000007-0000-4000-8001-000000000000/conv-1`, async ({ request }) => {
        capturedBody = await request.json();
        return HttpResponse.json([
          { id: '00000042-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: 'a1', name: 'Agent One', project_id: '00000007-0000-4000-8001-000000000000' } },
        ]);
      }),
    );

    const result = await addParticipantIntoConversation({
      projectId: '00000007-0000-4000-8001-000000000000',
      conversationId: 'conv-1',
      participants: [{ entity_name: 'application', entity_meta: { id: 'a1', name: 'Agent One' } }],
    });

    expect(capturedBody).toEqual([{ entity_name: 'application', entity_meta: { id: 'a1', name: 'Agent One' } }]);
    expect(result).toEqual([
      {
        id: '00000042-0000-4000-8001-000000000000',
        entityName: 'application',
        entityMeta: { id: 'a1', name: 'Agent One', projectId: '00000007-0000-4000-8001-000000000000' },
      },
    ]);
  });

  it('falls back entity_name to "dummy" for an unrecognised wire value', async () => {
    server.use(
      http.post(`${BASE}/elitea_core/participants/prompt_lib/00000007-0000-4000-8001-000000000000/conv-1`, () =>
        HttpResponse.json([{ id: '00000001-0000-4000-8001-000000000000', entity_name: 'not-a-real-type' }]),
      ),
    );
    const result = await addParticipantIntoConversation({ projectId: '00000007-0000-4000-8001-000000000000', conversationId: 'conv-1', participants: [] });
    expect(result[0]?.entityName).toBe('dummy');
  });

  it('sends more than 100 people in batches of at most 100, in order, and answers every row (issue 3909)', async () => {
    const sizes: number[] = [];
    server.use(
      http.post(`${BASE}/elitea_core/participants/prompt_lib/00000007-0000-4000-8001-000000000000/conv-1`, async ({ request }) => {
        const body = (await request.json()) as { entity_meta: { id: string } }[];
        sizes.push(body.length);
        return HttpResponse.json(body.map((row) => ({ id: Number(row.entity_meta.id), entity_name: 'user', entity_meta: row.entity_meta })));
      }),
    );
    const people = Array.from({ length: 205 }, (_unused, index) => ({ entity_name: 'user', entity_meta: { id: String(index + 1) } }));
    const result = await addParticipantIntoConversation({ projectId: '00000007-0000-4000-8001-000000000000', conversationId: 'conv-1', participants: people });
    expect(sizes).toEqual([100, 100, 5]);
    expect(result.map((row) => row.id)).toEqual(people.map((row) => row.entity_meta.id));
  });

  it('rejects a failed later batch with the rows the earlier batches added', async () => {
    let calls = 0;
    server.use(
      http.post(`${BASE}/elitea_core/participants/prompt_lib/00000007-0000-4000-8001-000000000000/conv-1`, async ({ request }) => {
        calls += 1;
        const body = (await request.json()) as { entity_meta: { id: string } }[];
        if (calls === 2) return HttpResponse.json({ error: 'no' }, { status: 500 });
        return HttpResponse.json(body.map((row) => ({ id: Number(row.entity_meta.id), entity_name: 'user', entity_meta: row.entity_meta })));
      }),
    );
    const people = Array.from({ length: 150 }, (_unused, index) => ({ entity_name: 'user', entity_meta: { id: String(index + 1) } }));
    const failure: unknown = await addParticipantIntoConversation({ projectId: '00000007-0000-4000-8001-000000000000', conversationId: 'conv-1', participants: people }).catch((reason: unknown) => reason);
    expect(failure).toBeInstanceOf(Error);
    expect((failure as { added: unknown[] }).added).toHaveLength(100);
  });
});

describe('deleteParticipantFromConversation', () => {
  it('DELETEs elitea_core/participant/prompt_lib/{projectId}/{conversationId}/{id} and resolves void on 204', async () => {
    let called = false;
    server.use(
      http.delete(`${BASE}/elitea_core/participant/prompt_lib/00000007-0000-4000-8001-000000000000/conv-1/p-1`, () => {
        called = true;
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const result = await deleteParticipantFromConversation({ projectId: '00000007-0000-4000-8001-000000000000', conversationId: 'conv-1', id: 'p-1' });
    expect(called).toBe(true);
    expect(result).toBeUndefined();
  });
});

describe('updateParticipantSettings', () => {
  it('PUTs elitea_core/entity_settings/prompt_lib/{projectId}/{conversationId}/{participantId} and returns the echoed entity_settings', async () => {
    let capturedBody: unknown;
    server.use(
      http.put(`${BASE}/elitea_core/entity_settings/prompt_lib/00000007-0000-4000-8001-000000000000/conv-1/p-1`, async ({ request }) => {
        capturedBody = await request.json();
        return HttpResponse.json({ entity_settings: { agent_type: 'pipeline', version_id: 'v2' } });
      }),
    );
    const result = await updateParticipantSettings({
      projectId: '00000007-0000-4000-8001-000000000000',
      conversationId: 'conv-1',
      participantId: 'p-1',
      settings: { agent_type: 'pipeline', version_id: 'v2' },
    });
    expect(capturedBody).toEqual({ agent_type: 'pipeline', version_id: 'v2' });
    expect(result).toEqual({ agent_type: 'pipeline', version_id: 'v2' });
  });
});

describe('updateParticipantLlmSettings', () => {
  it('PATCHes elitea_core/entity_settings/prompt_lib/{projectId}/{conversationId} with the one-element [{participant_id, llm_settings}] array BatchUpdateEntitySettings decodes (A14, ELITEA-0386)', async () => {
    let capturedBody: unknown;
    server.use(
      http.patch(`${BASE}/elitea_core/entity_settings/prompt_lib/00000007-0000-4000-8001-000000000000/conv-1`, async ({ request }) => {
        capturedBody = await request.json();
        return HttpResponse.json({ ok: true });
      }),
    );
    const result = await updateParticipantLlmSettings({
      projectId: '00000007-0000-4000-8001-000000000000',
      conversationId: 'conv-1',
      participantId: 'p-1',
      llm_settings: { temperature: 0.5 },
    });
    // Array, keyed by `participant_id` — matches `ConversationsRepo
    // .BatchUpdateEntitySettings` reading `s["participant_id"]` (conversations
    // .go:904), not the plain `{llm_settings}` object the old app sent.
    expect(capturedBody).toEqual([{ participant_id: 'p-1', llm_settings: { temperature: 0.5 } }]);
    expect(result).toEqual({ ok: true });
  });

  it('spreads currentEntitySettings first so version_id/variables/icon_meta survive the full-replace repo write', async () => {
    let capturedBody: unknown;
    server.use(
      http.patch(`${BASE}/elitea_core/entity_settings/prompt_lib/00000007-0000-4000-8001-000000000000/conv-1`, async ({ request }) => {
        capturedBody = await request.json();
        return HttpResponse.json({ ok: true });
      }),
    );
    await updateParticipantLlmSettings({
      projectId: '00000007-0000-4000-8001-000000000000',
      conversationId: 'conv-1',
      participantId: 'p-1',
      currentEntitySettings: { version_id: 'v2', variables: [{ name: 'x' }], icon_meta: { url: 'i.png' } },
      llm_settings: { temperature: 0.9 },
    });
    expect(capturedBody).toEqual([
      { participant_id: 'p-1', version_id: 'v2', variables: [{ name: 'x' }], icon_meta: { url: 'i.png' }, llm_settings: { temperature: 0.9 } },
    ]);
  });
});

const P3 = '00000003-0000-4000-8001-000000000000';
const OTHER_CHAT = '00000008-0000-4000-8001-000000000000';
const OTHER_PROJECT = '00000004-0000-4000-8001-000000000000';

describe('the chat read again after a participant changes (issue 4458)', () => {
  const GUID = '3f2a0000-0000-4000-8000-000000000001';

  it('reads the chat again after the mutation, and only that chat of that project', async () => {
    server.use(http.delete(`${BASE}/elitea_core/participant/prompt_lib/${P3}/:conversation/9`, () => new HttpResponse(null, { status: 204 })));
    const client = new QueryClient();
    const details = (projectId: string, id: string) => ['conversation', 'details', projectId, id];
    client.setQueryData(details(P3, GUID), { id: GUID });
    client.setQueryData(details(P3, OTHER_CHAT), { id: OTHER_CHAT });
    // Another project's chat under the same GUID is not this project's cache.
    client.setQueryData(details(OTHER_PROJECT, GUID), { id: GUID });

    const wrapper = ({ children }: { readonly children: ReactNode }) => createElement(QueryClientProvider, { client }, children);
    const { result } = renderHook(() => useDeleteParticipantMutation(), { wrapper });
    await result.current.mutateAsync({ projectId: P3, conversationId: GUID, id: '9' });

    const isStale = (projectId: string, id: string) => client.getQueryState(details(projectId, id))?.isInvalidated;
    expect([isStale(P3, GUID), isStale(P3, OTHER_CHAT), isStale(OTHER_PROJECT, GUID)]).toEqual([true, false, false]);
  });
});
