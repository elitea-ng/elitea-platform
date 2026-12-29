import { act, render, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useChatBoxInternalTools } from './useChatBoxInternalTools';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { http, HttpResponse } from 'msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getGetCurrentAuthorResponseMock } from '@/shared/api/generated/social/social.msw';
import { server } from '@/test/setup';

const edit = vi.fn<(body: Record<string, unknown>) => Promise<void>>();
async function mount(params: Parameters<typeof useChatBoxInternalTools>[0]) {
  const result = { current: undefined as ReturnType<typeof useChatBoxInternalTools> | undefined };
  function Probe() { result.current = useChatBoxInternalTools(params); return null; }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const route = createRootRoute({ component: Probe });
  const router = createRouter({ routeTree: route, history: createMemoryHistory({ initialEntries: ['/'] }) });
  const rendered = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  await waitFor(() => expect(result.current?.internalToolsButtonTools.some(tool => tool.key === 'internal_mcp')).toBe(true));
  return { result: result as { current: ReturnType<typeof useChatBoxInternalTools> }, unmount: rendered.unmount, client };
}

const existing = { conversationId: '00000017-0000-4000-8001-000000000000', projectId: '00000007-0000-4000-8001-000000000000', conversationMeta: { other: true, internal_tools: [] }, isAgentsPage: false };
function deferred() {
  let resolve = () => undefined as void;
  let reject = (_error: Error) => undefined as void;
  const promise = new Promise<void>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  edit.mockReset().mockResolvedValue(undefined);
  server.use(http.get('/api/v2/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ mcp_enabled: true, mcp_in_menu_enabled: true })));
  server.use(http.put('/api/v2/elitea_core/conversation/prompt_lib/00000007-0000-4000-8001-000000000000/00000017-0000-4000-8001-000000000000', async ({ request }) => {
    const body = await request.json() as Record<string, unknown>;
    try { await edit(body); } catch { return HttpResponse.json({ error: 'save failed' }, { status: 500 }); }
    return HttpResponse.json({ id: '00000017-0000-4000-8001-000000000000', ...body });
  }));
});
afterEach(resetGeneratedClient);
describe('chat internal tools selection', () => {
  it('keeps new-chat selection locally for creation without editing a missing conversation', async () => {
    const { result } = await mount({ ...existing, conversationId: undefined });
    act(() => result.current.handleInternalToolChange('internal_mcp', true));
    expect(result.current.internalToolsButtonTools.find(tool => tool.key === 'internal_mcp')?.enabled).toBe(true);
    expect(await result.current.getInternalToolsForSend()).toEqual(['internal_mcp']);
    expect(edit).not.toHaveBeenCalled();
  });

  it('waits for the durable update before permitting execution and restores selection on reload', async () => {
    const save = deferred();
    edit.mockReturnValue(save.promise);
    const { result, unmount } = await mount(existing);
    act(() => result.current.handleInternalToolChange('internal_mcp', true));
    const ready = vi.fn();
    const sending = result.current.getInternalToolsForSend().then(ready);
    await waitFor(() => expect(edit).toHaveBeenCalledTimes(1));
    expect(edit).toHaveBeenCalledWith({ meta: { other: true, internal_tools: ['internal_mcp'] } });
    expect(ready).not.toHaveBeenCalled();
    await act(async () => { save.resolve(); await sending; });
    expect(ready).toHaveBeenCalledWith(['internal_mcp']);
    unmount();
    const persisted = { ...existing, conversationMeta: { other: true, internal_tools: ['internal_mcp'] } };
    const reload = await mount(persisted);
    expect(reload.result.current.internalToolsButtonTools.find(tool => tool.key === 'internal_mcp')?.enabled).toBe(true);
  });

  it('serializes rapid changes and deduplicates enabling the same tool', async () => {
    const save = deferred();
    edit.mockReturnValueOnce(save.promise);
    const { result } = await mount(existing);
    act(() => {
      result.current.handleInternalToolChange('internal_mcp', true);
      result.current.handleInternalToolChange('internal_mcp', true);
      result.current.handleInternalToolChange('internal_mcp', false);
    });
    await waitFor(() => expect(edit).toHaveBeenCalledTimes(1));
    expect(edit).toHaveBeenCalledTimes(1);
    await act(async () => { save.resolve(); await result.current.getInternalToolsForSend(); });
    expect(edit.mock.calls.map(([input]) => (input['meta'] as { internal_tools: string[] }).internal_tools)).toEqual([['internal_mcp'], ['internal_mcp'], []]);
    expect(result.current.isUpdatingInternalToolsConfig).toBe(false);
  });

  it('rejects execution and rolls back display after persistence fails', async () => {
    edit.mockRejectedValue(new Error('save failed'));
    const { result } = await mount(existing);
    act(() => result.current.handleInternalToolChange('internal_mcp', true));
    await act(async () => { await expect(result.current.getInternalToolsForSend()).rejects.toThrow(); });
    expect(result.current.internalToolsButtonTools.find(tool => tool.key === 'internal_mcp')?.enabled).toBe(false);
  });
});

// Issue 3362: the Modules list used to drop `available`/`unavailableReason`, so Image creation looked switchable on a
// deployment without an image model and an already-enabled one looked on.
describe('a tool the deployment cannot run (issue 3362)', () => {
  it('reads as unavailable and off, with the reason, even when the conversation has it on', async () => {
    server.use(http.get('/api/v2/elitea_core/runtime_capabilities', () => HttpResponse.json({
      worker: 'rust',
      internal_tools: { image_generation: false, pyodide: true },
      hidden_toolkit_types: [],
    })));
    const { result } = await mount({ ...existing, conversationMeta: { internal_tools: ['image_generation'] } });
    await waitFor(() => expect(result.current.internalToolsButtonTools.find((tool) => tool.key === 'image_generation')?.unavailableReason)
      .toBe('No image model is configured for this deployment'));
    const image = result.current.internalToolsButtonTools.find((tool) => tool.key === 'image_generation');
    expect(image?.available).toBe(false);
    expect(image?.enabled).toBe(false);
    const sandbox = result.current.internalToolsButtonTools.find((tool) => tool.key === 'pyodide');
    expect(sandbox?.available).toBe(true);
    expect(sandbox?.unavailableReason).toBeUndefined();
  });

  it('is neither sent with the turn nor switched on', async () => {
    server.use(http.get('/api/v2/elitea_core/runtime_capabilities', () => HttpResponse.json({
      worker: 'rust',
      internal_tools: { image_generation: false, planner: true },
      hidden_toolkit_types: [],
    })));
    const { result } = await mount({ ...existing, conversationMeta: { internal_tools: ['image_generation', 'planner'] } });
    await waitFor(() => expect(result.current.internalToolsButtonTools.find((tool) => tool.key === 'image_generation')?.unavailableReason)
      .toBeDefined());
    expect(await result.current.getInternalToolsForSend()).toEqual(['planner']);
    act(() => result.current.handleInternalToolChange('image_generation', true));
    expect(edit).not.toHaveBeenCalled();
  });
});

// #3717: a new chat starts with the person's Default Modules for chats (Settings › General); an existing one does not.
describe('a new chat inherits the Default Modules for chats (#3717)', () => {
  let personalization: Record<string, unknown> = {};
  beforeEach(() => {
    personalization = { default_ask_user_enabled: true, default_agent_planner_enabled: true };
    server.use(http.get('/api/v2/social/author', () => HttpResponse.json({ ...getGetCurrentAuthorResponseMock(), personalization })));
  });
  const enabled = (result: { current: ReturnType<typeof useChatBoxInternalTools> }, key: string) =>
    result.current.internalToolsButtonTools.find((tool) => tool.key === key)?.enabled;
  const newChat = { conversationId: undefined, projectId: '00000007-0000-4000-8001-000000000000', conversationMeta: undefined, isAgentsPage: false };

  it('starts with Ask User on and sends it with the first message', async () => {
    const { result } = await mount(newChat);
    await waitFor(() => expect(enabled(result, 'ask_user')).toBe(true));
    // The agents default is not a chat default.
    expect(enabled(result, 'planner')).toBe(false);
    expect(await result.current.getInternalToolsForSend()).toEqual(['ask_user']);
    expect(edit).not.toHaveBeenCalled();
  });

  describe('Web search, which is off for everyone until a person stores a true under v1’s key', () => {
    const capabilities = (webSearch: boolean) =>
      server.use(http.get('/api/v2/elitea_core/runtime_capabilities', () => HttpResponse.json({
        worker: 'rust', internal_tools: { image_generation: false, swarm: false, web_search: webSearch }, hidden_toolkit_types: [],
      })));

    it('starts on, with no click, and is sent with the first message when the person stored a true and a provider is connected', async () => {
      personalization = { default_web_search_enabled: true };
      capabilities(true);
      const { result } = await mount(newChat);
      await waitFor(() => expect(enabled(result, 'web_search')).toBe(true));
      expect(await result.current.getInternalToolsForSend()).toEqual(['web_search']);
      expect(edit).not.toHaveBeenCalled();
    });

    it('starts off for everybody else, and is not sent', async () => {
      personalization = { default_ask_user_enabled: true };
      capabilities(true);
      const { result } = await mount(newChat);
      await waitFor(() => expect(enabled(result, 'ask_user')).toBe(true));
      expect(enabled(result, 'web_search')).toBe(false);
      expect(await result.current.getInternalToolsForSend()).toEqual(['ask_user']);
    });

    it('says the toolkit type is not allowed, not that no provider is connected, when the platform or project forbids it', async () => {
      personalization = { default_web_search_enabled: true };
      server.use(http.get('/api/v2/elitea_core/runtime_capabilities', () => HttpResponse.json({
        worker: 'rust', internal_tools: { image_generation: false, swarm: false, web_search: false },
        internal_tool_reasons: { web_search: 'toolkit_type_not_allowed' }, hidden_toolkit_types: [],
      })));
      const { result } = await mount(newChat);
      await waitFor(() => expect(result.current.internalToolsButtonTools.find((tool) => tool.key === 'web_search')?.unavailableReason).toBe('Web search is not allowed in this project'));
      expect(enabled(result, 'web_search')).toBe(false);
      expect(await result.current.getInternalToolsForSend()).toEqual([]);
    });

    it('is neither on nor sent while no search provider is connected, whatever the profile says, and says why', async () => {
      personalization = { default_web_search_enabled: true };
      capabilities(false);
      const { result } = await mount(newChat);
      await waitFor(() => expect(result.current.internalToolsButtonTools.find((tool) => tool.key === 'web_search')?.unavailableReason).toBe('No search provider is connected'));
      expect(enabled(result, 'web_search')).toBe(false);
      expect(await result.current.getInternalToolsForSend()).toEqual([]);
      act(() => result.current.handleInternalToolChange('web_search', true));
      expect(await result.current.getInternalToolsForSend()).toEqual([]);
    });
  });

  it('a send before the profile is read waits for the defaults instead of losing them (issue 3935)', async () => {
    personalization = { default_ask_user_enabled: true, default_pyodide_enabled: true };
    const read = deferred();
    server.use(http.get('/api/v2/social/author', async () => {
      await read.promise;
      return HttpResponse.json({ ...getGetCurrentAuthorResponseMock(), personalization });
    }));
    const { result } = await mount(newChat);
    expect(enabled(result, 'ask_user')).toBe(false);
    const sending = result.current.getInternalToolsForSend();
    read.resolve();
    expect(await sending).toEqual(['ask_user', 'pyodide']);
  });

  it('sends what the menu shows when the profile cannot be read', async () => {
    server.use(http.get('/api/v2/social/author', () => HttpResponse.json({ error: 'boom' }, { status: 500 })));
    const { result } = await mount(newChat);
    expect(await result.current.getInternalToolsForSend()).toEqual([]);
    expect(enabled(result, 'ask_user')).toBe(false);
  });

  it('keeps the person’s own choice in the new chat', async () => {
    const { result } = await mount(newChat);
    await waitFor(() => expect(enabled(result, 'ask_user')).toBe(true));
    act(() => result.current.handleInternalToolChange('ask_user', false));
    act(() => result.current.handleInternalToolChange('planner', true));
    expect(await result.current.getInternalToolsForSend()).toEqual(['planner']);
  });

  it('re-seeds a mounted new chat when the defaults change in Settings', async () => {
    const { result, client } = await mount(newChat);
    await waitFor(() => expect(enabled(result, 'ask_user')).toBe(true));
    act(() => result.current.handleInternalToolChange('ask_user', false));
    personalization = { default_planner_enabled: true };
    await act(async () => { await client.invalidateQueries(); });
    await waitFor(() => expect(enabled(result, 'planner')).toBe(true));
    expect(enabled(result, 'ask_user')).toBe(false);
  });

  it('leaves an existing conversation’s modules as they are', async () => {
    const { result } = await mount(existing);
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(enabled(result, 'ask_user')).toBe(false);
    expect(await result.current.getInternalToolsForSend()).toEqual([]);
  });

  it('does not seed an agent’s test chat', async () => {
    const { result } = await mount({ ...newChat, isAgentsPage: true });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(enabled(result, 'ask_user')).toBe(false);
  });
});
