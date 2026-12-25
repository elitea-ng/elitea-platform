/**
 * The hook's own wiring, over MSW.
 *
 * Separate from `useAddEntityParticipant.test.ts` because it needs a
 * `QueryClientProvider` wrapper (so a `.tsx` file), and because that sibling
 * deliberately runs without a React tree at all. R-M1 forbids `vi.mock`, so
 * the version lookup and the participant POST are served as real requests —
 * which is the point here: the two round trips, and their order, ARE the
 * defect this file covers.
 */
import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { server } from '@/test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { createCreatedParticipantChannel } from '@/shared/lib/createdParticipantChannel';

import { useAddEntityParticipant } from './useAddEntityParticipant';

const BASE = '/api/v2';

/** The row shape the "+" menu is populated from: a LIST row, carrying no version. */
const AGENT_LIST_ROW = {
  // Ids are strings on this wire: "Numeric id serialized as string"
  // (`shared/api/generated/model/applicationVersionDetail.zod.ts:54`).
  id: '00000012-0000-4000-8001-000000000000',
  project_id: '00000002-0000-4000-8001-000000000000',
  name: 'RustProbe',
  agent_type: 'openai',
  participantType: 'application',
  meta: {},
};

const NO_PARTICIPANTS: readonly [] = [];

let addedBodies: unknown[] = [];

function createWrapper(): ({ children }: { children: ReactNode }) => ReactNode {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return function Wrapper({ children }: { children: ReactNode }): ReactNode {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  };
}

beforeEach(() => {
  addedBodies = [];
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    // The DETAIL endpoint — the only place a version comes from.
    http.get(`${BASE}/elitea_core/application/prompt_lib/00000002-0000-4000-8001-000000000000/00000012-0000-4000-8001-000000000000`, () => HttpResponse.json({
      id: '00000012-0000-4000-8001-000000000000',
      project_id: '00000002-0000-4000-8001-000000000000',
      name: 'RustProbe',
      agent_type: 'openai',
      version_details: { id: '00000034-0000-4000-8001-000000000000', name: 'latest' },
      versions: [{ id: '33', name: 'v1' }, { id: '00000034-0000-4000-8001-000000000000', name: 'latest' }],
    })),
    http.post(`${BASE}/elitea_core/participants/prompt_lib/00000002-0000-4000-8001-000000000000/00000077-0000-4000-8001-000000000000`, async ({ request }) => {
      addedBodies.push(await request.json());
      return HttpResponse.json([
        { id: '00000101-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000012-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'RustProbe' }, entity_settings: { version_id: '00000034-0000-4000-8001-000000000000' } },
      ]);
    }),
    http.get(`${BASE}/elitea_core/conversation/prompt_lib/00000002-0000-4000-8001-000000000000/00000077-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '00000077-0000-4000-8001-000000000000', name: 'New Chat', participants: [] })),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('useAddEntityParticipant on a chat with no conversation', () => {
  it('creates the conversation, resolves the version, and attaches the agent — the click used to do nothing at all', async () => {
    const createConversation = vi.fn(() => Promise.resolve({ id: '00000077-0000-4000-8001-000000000000', uuid: 'u-77' }));
    const onConversationCreated = vi.fn();
    const onChangeParticipant = vi.fn();
    const { result } = renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: undefined,
      participants: NO_PARTICIPANTS,
      onChangeParticipant,
      createConversation,
      onConversationCreated,
    }), { wrapper: createWrapper() });

    act(() => { result.current.onSelectParticipant(AGENT_LIST_ROW); });

    await waitFor(() => { expect(addedBodies).toHaveLength(1); });
    expect(createConversation).toHaveBeenCalledTimes(1);
    // The whole point of the version lookup: without `version_id` the
    // resolver's join finds no row and every turn answers 422.
    const [posted] = addedBodies as { entity_name: string; entity_meta: Record<string, unknown>; entity_settings: Record<string, unknown> }[][];
    expect(posted?.[0]?.entity_name).toBe('application');
    expect(posted?.[0]?.entity_meta['id']).toBe('00000012-0000-4000-8001-000000000000');
    expect(posted?.[0]?.entity_settings['version_id']).toBe('00000034-0000-4000-8001-000000000000');
    await waitFor(() => { expect(onConversationCreated).toHaveBeenCalledWith({ id: '00000077-0000-4000-8001-000000000000', uuid: 'u-77', activeParticipantId: '00000101-0000-4000-8001-000000000000' }); });
    expect(onChangeParticipant.mock.calls[0]?.[0]).toMatchObject({ id: '00000101-0000-4000-8001-000000000000', entityName: 'application' });
  });

  it('lets the row be picked again after a selection that settled without adding anything', async () => {
    // `applyParticipantSelection` RESOLVES — it does not reject — on several
    // no-op paths; this one is `conversationForSelection` returning undefined
    // because the create call produced no id. Pending was cleared only by
    // `.catch` or by the `participants` prop changing, and neither happens
    // here, so the "+"-menu row stayed disabled for the rest of the session
    // and the user could never retry.
    const createConversation = vi.fn(() => Promise.resolve(undefined));
    const { result } = renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: undefined,
      participants: NO_PARTICIPANTS,
      createConversation,
    }), { wrapper: createWrapper() });

    act(() => { result.current.onSelectParticipant(AGENT_LIST_ROW); });
    // In flight the key IS held — that is the double-click guard, and it stays.
    expect(result.current.getParticipantMenuState(AGENT_LIST_ROW).pending).toBe(true);

    await waitFor(() => { expect(createConversation).toHaveBeenCalledTimes(1); });
    await waitFor(() => { expect(result.current.getParticipantMenuState(AGENT_LIST_ROW).pending).toBeUndefined(); });
    expect(addedBodies).toHaveLength(0);
  });

  it('still refuses without a project, which is the other half of the route', async () => {
    const createConversation = vi.fn(() => Promise.resolve({ id: '00000077-0000-4000-8001-000000000000' }));
    const { result } = renderHook(() => useAddEntityParticipant({
      projectId: undefined,
      conversationId: undefined,
      participants: NO_PARTICIPANTS,
      createConversation,
    }), { wrapper: createWrapper() });

    act(() => { result.current.onSelectParticipant(AGENT_LIST_ROW); });

    await Promise.resolve();
    expect(createConversation).not.toHaveBeenCalled();
    expect(addedBodies).toHaveLength(0);
  });
});

describe('useAddEntityParticipant: share history from (issue 1669)', () => {
  it('asks before adding an agent to a conversation with messages, and "now" sends since_joined', async () => {
    const { result } = renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: '00000077-0000-4000-8001-000000000000',
      participants: NO_PARTICIPANTS,
      hasMessages: true,
    }), { wrapper: createWrapper() });

    act(() => { result.current.onSelectParticipant(AGENT_LIST_ROW); });
    expect(result.current.shareHistory.open).toBe(true);
    expect(addedBodies).toHaveLength(0);

    act(() => { result.current.shareHistory.onChoose('now'); });
    expect(result.current.shareHistory.open).toBe(false);
    await waitFor(() => { expect(addedBodies).toHaveLength(1); });
    const [posted] = addedBodies as { entity_settings: Record<string, unknown> }[][];
    expect(posted?.[0]?.entity_settings['context_history']).toBe('since_joined');
  });

  it('adds nothing when the question is dismissed', async () => {
    const { result } = renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: '00000077-0000-4000-8001-000000000000',
      participants: NO_PARTICIPANTS,
      hasMessages: true,
    }), { wrapper: createWrapper() });

    act(() => { result.current.onSelectParticipant(AGENT_LIST_ROW); });
    act(() => { result.current.shareHistory.onCancel(); });
    await Promise.resolve();
    expect(result.current.shareHistory.open).toBe(false);
    expect(addedBodies).toHaveLength(0);
  });

  it('selects, never detaches, an agent that joined while the question was open', async () => {
    const deleted = vi.fn();
    server.use(http.delete(`${BASE}/elitea_core/participant/*`, () => { deleted(); return new HttpResponse(null, { status: 204 }); }));
    const onChangeParticipant = vi.fn();
    const joined = { id: '41', entityName: 'application' as const, entityMeta: { id: '00000012-0000-4000-8001-000000000000', projectId: '00000002-0000-4000-8001-000000000000' }, entitySettings: {} };
    const { result, rerender } = renderHook((props: { readonly participants: readonly (typeof joined)[] }) => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: '00000077-0000-4000-8001-000000000000',
      participants: props.participants,
      onChangeParticipant,
      hasMessages: true,
    }), { wrapper: createWrapper(), initialProps: { participants: [] as readonly (typeof joined)[] } });

    act(() => { result.current.onSelectParticipant(AGENT_LIST_ROW); });
    expect(result.current.shareHistory.open).toBe(true);
    rerender({ participants: [joined] });
    act(() => { result.current.shareHistory.onChoose('now'); });
    await Promise.resolve();

    expect(onChangeParticipant).toHaveBeenCalledWith(joined);
    expect(deleted).not.toHaveBeenCalled();
    expect(addedBodies).toHaveLength(0);
  });

  it('does not ask on an empty conversation', async () => {
    const { result } = renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: '00000077-0000-4000-8001-000000000000',
      participants: NO_PARTICIPANTS,
      hasMessages: false,
    }), { wrapper: createWrapper() });

    act(() => { result.current.onSelectParticipant(AGENT_LIST_ROW); });
    expect(result.current.shareHistory.open).toBe(false);
    await waitFor(() => { expect(addedBodies).toHaveLength(1); });
    const [posted] = addedBodies as { entity_settings: Record<string, unknown> }[][];
    expect(posted?.[0]?.entity_settings).not.toHaveProperty('context_history');
  });
});

// Issues 3361 and 3395: an agent created from the chat's "+" > Create is delivered on the channel and must take the
// picker's path. Before the fix nothing listened, so a draft chat never got the agent and an existing chat kept its
// old active participant.
describe('an agent created from a draft chat (issues 3361, 3395)', () => {
  it('creates the conversation once, attaches the created agent, and makes it the active participant', async () => {
    const channel = createCreatedParticipantChannel();
    const createConversation = vi.fn(() => Promise.resolve({ id: '00000077-0000-4000-8001-000000000000', uuid: 'u-77' }));
    const onConversationCreated = vi.fn();
    const onChangeParticipant = vi.fn();
    renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: undefined,
      participants: NO_PARTICIPANTS,
      onChangeParticipant,
      createConversation,
      onConversationCreated,
      createdParticipants: channel,
    }), { wrapper: createWrapper() });

    // The created agent as the editor hands it over: it already carries its version, so no detail read is needed.
    let delivered = false;
    act(() => {
      delivered = channel.deliver({ participantType: 'application', id: '00000012-0000-4000-8001-000000000000', name: 'RustProbe', project_id: '00000002-0000-4000-8001-000000000000', version_details: { id: '00000034-0000-4000-8001-000000000000' } });
    });

    expect(delivered).toBe(true);
    await waitFor(() => { expect(addedBodies).toHaveLength(1); });
    expect(createConversation).toHaveBeenCalledTimes(1);
    const [posted] = addedBodies as { entity_meta: Record<string, unknown>; entity_settings: Record<string, unknown> }[][];
    expect(posted?.[0]?.entity_meta['id']).toBe('00000012-0000-4000-8001-000000000000');
    expect(posted?.[0]?.entity_settings['version_id']).toBe('00000034-0000-4000-8001-000000000000');
    await waitFor(() => { expect(onConversationCreated).toHaveBeenCalledWith({ id: '00000077-0000-4000-8001-000000000000', uuid: 'u-77', activeParticipantId: '00000101-0000-4000-8001-000000000000' }); });
    expect(onChangeParticipant.mock.calls[0]?.[0]).toMatchObject({ id: '00000101-0000-4000-8001-000000000000', entityName: 'application' });
  });

  // Issue 3537 (owner decision 2026-12-11): in a chat with messages the created agent still asks "Share history
  // from", and after the answer it is attached and made active.
  it('asks "Share history from" in a chat with messages, then makes the created agent active', async () => {
    const channel = createCreatedParticipantChannel();
    const onChangeParticipant = vi.fn();
    const { result } = renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: '00000077-0000-4000-8001-000000000000',
      participants: NO_PARTICIPANTS,
      onChangeParticipant,
      hasMessages: true,
      createdParticipants: channel,
    }), { wrapper: createWrapper() });

    act(() => { channel.deliver({ participantType: 'application', id: '00000012-0000-4000-8001-000000000000', name: 'RustProbe', project_id: '00000002-0000-4000-8001-000000000000', version_details: { id: '00000034-0000-4000-8001-000000000000' } }); });
    expect(result.current.shareHistory.open).toBe(true);
    expect(addedBodies).toHaveLength(0);

    act(() => { result.current.shareHistory.onChoose('start'); });
    await waitFor(() => { expect(addedBodies).toHaveLength(1); });
    await waitFor(() => { expect(onChangeParticipant).toHaveBeenCalledTimes(1); });
    expect(onChangeParticipant.mock.calls[0]?.[0]).toMatchObject({ id: '00000101-0000-4000-8001-000000000000', entityName: 'application' });
  });

  it('stops listening when the chat box unmounts', () => {
    const channel = createCreatedParticipantChannel();
    const { unmount } = renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: '00000077-0000-4000-8001-000000000000',
      participants: NO_PARTICIPANTS,
      createdParticipants: channel,
    }), { wrapper: createWrapper() });
    unmount();
    expect(channel.deliver({ participantType: 'application', id: '00000012-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000' })).toBe(false);
  });

  it('says so when the created entity cannot be attached', async () => {
    const channel = createCreatedParticipantChannel();
    const error = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const createConversation = vi.fn(() => Promise.reject(new Error('403')));
    const { result } = renderHook(() => useAddEntityParticipant({
      projectId: '00000002-0000-4000-8001-000000000000',
      conversationId: undefined,
      participants: NO_PARTICIPANTS,
      createConversation,
      createdParticipants: channel,
    }), { wrapper: createWrapper() });
    act(() => { channel.deliver({ participantType: 'application', id: '00000012-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', version_details: { id: '00000034-0000-4000-8001-000000000000' } }); });
    await waitFor(() => { expect(result.current.selectionError.message).toMatch(/could not be added/); });
    act(() => { result.current.selectionError.onDismiss(); });
    expect(result.current.selectionError.message).toBeUndefined();
    error.mockRestore();
  });
});
