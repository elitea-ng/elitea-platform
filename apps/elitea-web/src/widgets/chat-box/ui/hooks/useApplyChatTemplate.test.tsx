/**
 * "New chat" starts from the default template only for a click that made the request (issue 4237): no request, an
 * open conversation, or a project with no default leaves the chat as it was. The server is the test double (MSW): the
 * template list, the agent's detail and the add-participant route answer as elitea-main does.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { NewChatTemplateRequest } from '@/shared/lib/createdParticipantChannel';
import { server } from '@/test/setup';

import { useApplyChatTemplate } from './useApplyChatTemplate';

const BASE = '/api/v2';
const LIST = `${BASE}/elitea_core/chat_templates/prompt_lib/00000002-0000-4000-8001-000000000000/templates`;

const defaultTemplate = {
  id: '00000001-0000-4000-8001-000000000000',
  name: 'Support',
  is_default: true,
  participants: [{ kind: 'agent', id: '0000000b-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'Triage' }],
  created_at: '2026-12-22T10:00:00Z',
  updated_at: '2026-12-22T10:00:00Z',
};

let templates: unknown[];
let listStatus: number;
let added: unknown[];
let addStatus: number;
let listReads: number;

function wrapper({ children }: { readonly children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

function ask(): { request: NewChatTemplateRequest; consume: ReturnType<typeof vi.fn>; onSkipped: ReturnType<typeof vi.fn> } {
  const consume = vi.fn();
  const onSkipped = vi.fn();
  return { request: { consume, onSkipped }, consume, onSkipped };
}

describe('useApplyChatTemplate', () => {
  const createConversation = vi.fn(() => Promise.resolve({ id: '0000004d-0000-4000-8001-000000000000', uuid: 'u' }));
  const onConversationCreated = vi.fn();

  beforeEach(() => {
    vi.clearAllMocks();
    templates = [defaultTemplate];
    listStatus = 200;
    added = [];
    addStatus = 200;
    listReads = 0;
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(LIST, () => {
        listReads += 1;
        return listStatus === 200 ? HttpResponse.json({ items: templates, total: templates.length, limit: 5 }) : HttpResponse.json({ error: 'x' }, { status: listStatus });
      }),
      http.get(`${BASE}/elitea_core/application/prompt_lib/00000002-0000-4000-8001-000000000000/0000000b-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '0000000b-0000-4000-8001-000000000000', name: 'Triage', version_details: { id: '00000005-0000-4000-8001-000000000000' } })),
      http.post(`${BASE}/elitea_core/participants/prompt_lib/00000002-0000-4000-8001-000000000000/0000004d-0000-4000-8001-000000000000`, async ({ request }) => {
        if (addStatus !== 200) return HttpResponse.json({ error: 'forbidden' }, { status: addStatus });
        const body = (await request.json()) as { entity_name: string; entity_meta: { id: string } }[];
        added.push(...body);
        return HttpResponse.json(body.map((entry) => ({ id: '00000501-0000-4000-8001-000000000000', entity_name: entry.entity_name, entity_meta: { ...entry.entity_meta, id: String(entry.entity_meta.id), project_id: '00000002-0000-4000-8001-000000000000' }, entity_settings: {} })));
      }),
    );
  });
  afterEach(() => {
    resetGeneratedClient();
  });

  it('adds the default template to a new chat a "New chat" click asked for, and opens the conversation', async () => {
    const click = ask();
    renderHook(() => useApplyChatTemplate({ request: click.request, projectId: '00000002-0000-4000-8001-000000000000', conversationId: undefined, createConversation, onConversationCreated, modelReady: true }), { wrapper });
    await waitFor(() => expect(onConversationCreated).toHaveBeenCalledTimes(1));
    expect(click.consume).toHaveBeenCalledTimes(1);
    expect(added).toHaveLength(1);
    expect(onConversationCreated.mock.calls[0]?.[0]).toMatchObject({ id: '0000004d-0000-4000-8001-000000000000', activeParticipantId: '00000501-0000-4000-8001-000000000000' });
  });

  it('does nothing without the click\'s request: a chat made any other way is untouched, and nothing is read', async () => {
    renderHook(() => useApplyChatTemplate({ request: undefined, projectId: '00000002-0000-4000-8001-000000000000', conversationId: undefined, createConversation, onConversationCreated, modelReady: true }), { wrapper });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(listReads).toBe(0);
    expect(createConversation).not.toHaveBeenCalled();
    expect(added).toHaveLength(0);
  });

  it('does nothing in a conversation that already exists', async () => {
    renderHook(() => useApplyChatTemplate({ request: ask().request, projectId: '00000002-0000-4000-8001-000000000000', conversationId: 'abc', createConversation, onConversationCreated, modelReady: true }), { wrapper });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(listReads).toBe(0);
    expect(createConversation).not.toHaveBeenCalled();
  });

  it('forgets the ask when a conversation opens before the templates answer, and creates nothing', async () => {
    const click = ask();
    renderHook(() => useApplyChatTemplate({ request: click.request, projectId: '00000002-0000-4000-8001-000000000000', conversationId: 'abc', createConversation, onConversationCreated, modelReady: true }), { wrapper });
    await waitFor(() => expect(click.consume).toHaveBeenCalled());
    expect(createConversation).not.toHaveBeenCalled();
  });

  it('adds nothing and opens nothing once the chat box is gone', async () => {
    const click = ask();
    const view = renderHook(() => useApplyChatTemplate({ request: click.request, projectId: '00000002-0000-4000-8001-000000000000', conversationId: undefined, createConversation, onConversationCreated, modelReady: false }), { wrapper });
    view.unmount();
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(onConversationCreated).not.toHaveBeenCalled();
    expect(added).toHaveLength(0);
  });

  it('waits for the chat box\'s model before it creates the conversation', async () => {
    const click = ask();
    const view = renderHook(
      (props: { modelReady: boolean }) => useApplyChatTemplate({ request: click.request, projectId: '00000002-0000-4000-8001-000000000000', conversationId: undefined, createConversation, onConversationCreated, modelReady: props.modelReady }),
      { wrapper, initialProps: { modelReady: false } },
    );
    await new Promise((resolve) => setTimeout(resolve, 150));
    expect(createConversation).not.toHaveBeenCalled();
    view.rerender({ modelReady: true });
    await waitFor(() => expect(createConversation).toHaveBeenCalledTimes(1));
  });

  it('forgets the ask and leaves an ordinary new chat when no template is the default', async () => {
    templates = [{ ...defaultTemplate, is_default: false }];
    const click = ask();
    renderHook(() => useApplyChatTemplate({ request: click.request, projectId: '00000002-0000-4000-8001-000000000000', conversationId: undefined, createConversation, onConversationCreated, modelReady: true }), { wrapper });
    await waitFor(() => expect(click.consume).toHaveBeenCalledTimes(1));
    expect(createConversation).not.toHaveBeenCalled();
  });

  it('forgets the ask when the templates cannot be read', async () => {
    listStatus = 500;
    const click = ask();
    renderHook(() => useApplyChatTemplate({ request: click.request, projectId: '00000002-0000-4000-8001-000000000000', conversationId: undefined, createConversation, onConversationCreated, modelReady: true }), { wrapper });
    await waitFor(() => expect(click.consume).toHaveBeenCalledTimes(1));
    expect(createConversation).not.toHaveBeenCalled();
  });

  it('names a participant the server refuses for this person and still opens the chat', async () => {
    addStatus = 403;
    const click = ask();
    renderHook(() => useApplyChatTemplate({ request: click.request, projectId: '00000002-0000-4000-8001-000000000000', conversationId: undefined, createConversation, onConversationCreated, modelReady: true }), { wrapper });
    await waitFor(() => expect(click.onSkipped).toHaveBeenCalledWith(['Triage']));
    expect(onConversationCreated).toHaveBeenCalledTimes(1);
    expect(onConversationCreated.mock.calls[0]?.[0]).toMatchObject({ id: '0000004d-0000-4000-8001-000000000000' });
  });
});
