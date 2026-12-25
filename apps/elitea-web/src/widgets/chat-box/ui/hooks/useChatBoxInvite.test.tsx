/**
 * Issue 3708: "Invite Users" in a new chat's "+" menu, in a team project, before the first message.
 * Issue 3910: the people waiting survive the first message, and reopening the picker shows them checked and removable.
 *
 * Only the network is substituted (MSW): the author, the grants and the add-participant call are the real hooks.
 */
import type { ReactElement, ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getGetCurrentAuthorMockHandler } from '@/shared/api/generated/social/social.msw';
import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { server } from '@/test/setup';

import { useChatBoxInvite } from './useChatBoxInvite';
import { guid } from '@/test/guid';

const BASE = '/api/v2';
const USERS_VIEW = 'configuration.users.users.view';

interface Added {
  readonly path: string;
  readonly body: unknown;
}

function serve(options: { personal?: string; grants?: string[]; addFails?: boolean; removed?: string[]; removeFails?: boolean } = {}): Added[] {
  const added: Added[] = [];
  server.use(
    getGetCurrentAuthorMockHandler({ id: 'me', name: 'Me', email: 'me@example.test', avatar: '', description: '', personal_project_id: options.personal ?? 'personal-1' }),
    getPermissionListMockHandler((options.grants ?? [USERS_VIEW]).map((name) => ({ name, enabled: true }))),
    http.post(`*/elitea_core/participants/prompt_lib/:projectId/:conversationId`, async ({ request }) => {
      const body = (await request.json()) as { entity_meta: { id: string } }[];
      added.push({ path: new URL(request.url).pathname, body });
      if (options.addFails) return HttpResponse.json({ error: 'no' }, { status: 500 });
      // The rows of this request, in order (v2.yaml `addConversationParticipants`): row id 100 + position.
      return HttpResponse.json(body.map((row, index) => ({ id: guid(100 + index), entity_name: 'user', entity_meta: row.entity_meta })));
    }),
    http.delete(`*/elitea_core/participant/prompt_lib/:projectId/:conversationId/:participantId`, ({ request }) => {
      options.removed?.push(new URL(request.url).pathname);
      return options.removeFails ? HttpResponse.json({ error: 'no' }, { status: 500 }) : new HttpResponse(null, { status: 204 });
    }),
  );
  return added;
}

function wrapper({ children }: { children: ReactNode }): ReactElement {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

type Params = Parameters<typeof useChatBoxInvite>[0];

function renderInvite(overrides: Partial<Params> = {}) {
  const params: Params = { projectId: 'team-9', conversationId: undefined, hasMessages: false, isAgentsPage: false, editorTest: undefined, ...overrides };
  return renderHook((props: Params) => useChatBoxInvite(props), { wrapper, initialProps: params });
}

const PICKED = [{ id: 'u-2', name: 'Ada' }, { id: 'u-3', name: 'Bo' }];

function selectedIds(result: { current: ReturnType<typeof useChatBoxInvite> }): string[] {
  return result.current.picker.selected.map((row) => String(row['id']));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('useChatBoxInvite', () => {
  it('is offered in a team project, before the first message, to a person who may list users', async () => {
    serve();
    const { result } = renderInvite();
    await waitFor(() => expect(result.current.menu).toEqual({ count: 0, onOpen: expect.any(Function) as unknown }));
  });

  it.each([
    ['a personal project', { projectId: 'personal-1' }, {}],
    ['after the first message', { hasMessages: true }, {}],
    ['the agents page', { isAgentsPage: true }, {}],
    ['the editor test pane', { editorTest: {} }, {}],
    ['a person without the users.view grant', {}, { grants: [] as string[] }],
  ])('is not offered on %s', async (_name, overrides, served) => {
    serve(served);
    const { result } = renderInvite(overrides);
    // Give the author and grants queries time to settle: the answer must stay "no".
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
    expect(result.current.menu).toBeUndefined();
  });

  it('keeps the people picked on a new chat and attaches them, as user participants, when the conversation is created', async () => {
    const added = serve();
    const created = vi.fn();
    const { result } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());

    act(() => result.current.picker.onAddUsers(PICKED));
    expect(added).toEqual([]);
    expect(result.current.menu?.count).toBe(2);

    act(() => result.current.wrapCreated(created)({ id: '00000077-0000-4000-8001-000000000000' }));
    await waitFor(() => expect(added).toHaveLength(1));
    expect(added[0]?.path).toMatch(/\/elitea_core\/participants\/prompt_lib\/team-9\/00000077-0000-4000-8001-000000000000$/);
    expect(added[0]?.body).toEqual([
      { entity_name: 'user', entity_meta: { id: 'u-2' }, entity_settings: {} },
      { entity_name: 'user', entity_meta: { id: 'u-3' }, entity_settings: {} },
    ]);
    expect(created).toHaveBeenCalledWith({ id: '00000077-0000-4000-8001-000000000000' });
    // No longer waiting, but still invited: they are in the chat now.
    await waitFor(() => expect(selectedIds(result)).toEqual(['u-2', 'u-3']));
  });

  it('shows the people already waiting to the picker as selected, once each', async () => {
    serve();
    const { result } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());

    act(() => result.current.picker.onAddUsers(PICKED));
    expect(result.current.menu?.count).toBe(2);
    expect(selectedIds(result)).toEqual(['u-2', 'u-3']);
    expect(result.current.picker.selected[0]).toEqual({ id: 'u-2', name: 'Ada' });
  });

  it('takes the picker\'s answer as the whole invited set: an unchecked person stops waiting (issue 3910)', async () => {
    const added = serve();
    const { result } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());

    act(() => result.current.picker.onAddUsers(PICKED));
    // Reopened: Ada unchecked, Cy added.
    act(() => result.current.picker.onAddUsers([PICKED[1] as { id: string }, { id: 'u-4', name: 'Cy' }]));
    expect(selectedIds(result)).toEqual(['u-3', 'u-4']);
    expect(result.current.menu?.count).toBe(2);

    act(() => result.current.wrapCreated(vi.fn())({ id: '00000077-0000-4000-8001-000000000000' }));
    await waitFor(() => expect(added).toHaveLength(1));
    expect(added[0]?.body).toEqual([
      { entity_name: 'user', entity_meta: { id: 'u-3' }, entity_settings: {} },
      { entity_name: 'user', entity_meta: { id: 'u-4' }, entity_settings: {} },
    ]);
  });

  it('attaches straight away to a conversation that exists but has no message yet', async () => {
    const added = serve();
    const { result } = renderInvite({ conversationId: '00000055-0000-4000-8001-000000000000' });
    await waitFor(() => expect(result.current.menu).toBeDefined());

    act(() => result.current.picker.onAddUsers(PICKED));
    await waitFor(() => expect(added).toHaveLength(1));
    expect(added[0]?.path).toMatch(/\/team-9\/00000055-0000-4000-8001-000000000000$/);
  });

  it('does not call the add when nobody is waiting', async () => {
    const added = serve();
    const created = vi.fn();
    const { result } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());

    act(() => result.current.wrapCreated(created)({ id: '00000077-0000-4000-8001-000000000000' }));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 30)); });
    expect(added).toEqual([]);
    expect(created).toHaveBeenCalledTimes(1);
  });

  it('says so when the people could not be attached, and still creates the chat', async () => {
    serve({ addFails: true });
    const created = vi.fn();
    const { result } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());

    act(() => result.current.picker.onAddUsers(PICKED));
    act(() => result.current.wrapCreated(created)({ id: '00000077-0000-4000-8001-000000000000' }));
    await waitFor(() => expect(result.current.picker.error).toMatch(/Could not add Ada, Bo to this chat/));
    expect(created).toHaveBeenCalledWith({ id: '00000077-0000-4000-8001-000000000000' });
  });

  it('does not carry people picked in one project into another project\'s chat', async () => {
    const added = serve();
    const created = vi.fn();
    const { result, rerender } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers(PICKED));
    expect(result.current.menu?.count).toBe(2);

    rerender({ projectId: 'team-10', conversationId: undefined, hasMessages: false, isAgentsPage: false, editorTest: undefined });
    await waitFor(() => expect(result.current.menu).toBeDefined());
    expect(result.current.menu?.count).toBe(0);
    act(() => result.current.wrapCreated(created)({ id: '00000078-0000-4000-8001-000000000000' }));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 30)); });
    expect(added).toEqual([]);
    expect(created).toHaveBeenCalledWith({ id: '00000078-0000-4000-8001-000000000000' });
  });

  it('attaches the people waiting even though the first message is already on screen when the chat is created (issue 3910)', async () => {
    const added = serve();
    const created = vi.fn();
    const { result, rerender } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers(PICKED));
    // The send shows the question first and only then announces the conversation it created.
    rerender({ projectId: 'team-9', conversationId: undefined, hasMessages: true, isAgentsPage: false, editorTest: undefined });
    expect(result.current.menu).toBeUndefined();
    act(() => result.current.wrapCreated(created)({ id: '00000077-0000-4000-8001-000000000000' }));
    await waitFor(() => expect(added).toHaveLength(1));
    expect(added[0]?.path).toMatch(/\/team-9\/00000077-0000-4000-8001-000000000000$/);
    expect(created).toHaveBeenCalledWith({ id: '00000077-0000-4000-8001-000000000000' });
  });

  it('does not attach waiting people when the invite is not open to this chat at creation', async () => {
    const added = serve();
    const { result, rerender } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers(PICKED));
    rerender({ projectId: 'team-9', conversationId: undefined, hasMessages: true, isAgentsPage: false, editorTest: {} });
    act(() => result.current.wrapCreated(vi.fn())({ id: '00000077-0000-4000-8001-000000000000' }));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 30)); });
    expect(added).toEqual([]);
  });

  it('neither checks nor offers the chat\'s people who joined another way; it checks the people it added (issue 3910)', async () => {
    serve();
    const participants = [
      { id: '00000010-0000-4000-8001-000000000000', entity_name: 'user', entity_meta: { id: 'me' } },
      { id: '00000011-0000-4000-8001-000000000000', entity_name: 'user', entity_meta: { id: 'u-1' }, meta: { user_name: 'Ida' } },
      { id: '00000012-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000005-0000-4000-8001-000000000000' } },
    ];
    const { result } = renderInvite({ conversationId: '00000055-0000-4000-8001-000000000000', participants });
    await waitFor(() => expect(result.current.menu).toBeDefined());
    expect(selectedIds(result)).toEqual([]);
    await waitFor(() => expect(result.current.picker.participants.map((row) => String((row['entity_meta'] as { id: string }).id))).toEqual(['u-1']));
    act(() => result.current.picker.onAddUsers([PICKED[0] as { id: string }]));
    await waitFor(() => expect(selectedIds(result), String(result.current.picker.error)).toEqual(['u-2']));
    expect(result.current.menu?.count).toBe(1);
  });

  it('removes a person it just added, by the participant row the add answered, without waiting for a refetch (issue 3910)', async () => {
    const removed: string[] = [];
    serve({ removed });
    const { result } = renderInvite({ conversationId: '00000055-0000-4000-8001-000000000000' });
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers(PICKED));
    await waitFor(() => expect(selectedIds(result)).toEqual(['u-2', 'u-3']));
    // Reopened: Ada unchecked.
    act(() => result.current.picker.onAddUsers([PICKED[1] as { id: string }]));
    await waitFor(() => expect(removed).toEqual(['/api/v2/elitea_core/participant/prompt_lib/team-9/00000055-0000-4000-8001-000000000000/00000100-0000-4000-8001-000000000000']));
    await waitFor(() => expect(selectedIds(result)).toEqual(['u-3']));
    expect(result.current.picker.error).toBeUndefined();
  });

  it('keeps the people it added when the screen moves onto the chat it just created', async () => {
    serve();
    const { result, rerender } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers(PICKED));
    act(() => result.current.wrapCreated(vi.fn())({ id: '00000077-0000-4000-8001-000000000000' }));
    rerender({ projectId: 'team-9', conversationId: '00000077-0000-4000-8001-000000000000', hasMessages: false, isAgentsPage: false, editorTest: undefined });
    await waitFor(() => expect(selectedIds(result)).toEqual(['u-2', 'u-3']));
  });

  it('names both who was not added and who was not removed when one save fails both ways', async () => {
    serve({ removeFails: true });
    const { result } = renderInvite({ conversationId: '00000055-0000-4000-8001-000000000000' });
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers([PICKED[0] as { id: string; name: string }]));
    await waitFor(() => expect(selectedIds(result)).toEqual(['u-2']));
    server.use(http.post(`*/elitea_core/participants/prompt_lib/:projectId/:conversationId`, () => HttpResponse.json({ error: 'no' }, { status: 500 })));
    act(() => result.current.picker.onAddUsers([PICKED[1] as { id: string; name: string }]));
    await waitFor(() => expect(result.current.picker.error).toBe('Could not add Bo to this chat. Add them from Participants. Could not remove Ada from this chat. Remove them from Participants.'));
  });

  it('never queues a person without a usable id', async () => {
    serve();
    const { result } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers([{ name: 'Nobody' }, { id: { nested: true } }, PICKED[0] as { id: string }]));
    expect(result.current.menu?.count).toBe(1);
  });

  it('says so, naming them, when the created chat carries no id to attach them to', async () => {
    const added = serve();
    const { result } = renderInvite();
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers(PICKED));
    act(() => result.current.wrapCreated(vi.fn())({ uuid: 'u-77' }));
    await waitFor(() => expect(result.current.picker.error).toMatch(/Could not add Ada, Bo/));
    expect(added).toEqual([]);
  });

  it('tells the host who is waiting, so the Participants list can show them (issue 4094)', async () => {
    serve();
    const onWaiting = vi.fn();
    const { result } = renderInvite({ onWaiting });
    await waitFor(() => expect(result.current.menu).toBeDefined());
    act(() => result.current.picker.onAddUsers([...PICKED]));
    expect(onWaiting).toHaveBeenLastCalledWith(PICKED);
    act(() => result.current.picker.onAddUsers([PICKED[1] as Record<string, unknown>]));
    expect(onWaiting).toHaveBeenLastCalledWith([PICKED[1]]);
  });
});
