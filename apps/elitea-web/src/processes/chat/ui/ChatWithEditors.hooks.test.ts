import { createElement, type ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { Participant } from '@/entities/participant';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { useEditorStateStore } from '@/shared/lib/editorState';
import { server } from '@/test/setup';
import { useNavBlockerStore } from '@/widgets/app-shell';

import { useChatWithEditors } from './ChatWithEditors.hooks';

/**
 * A query client, because the canvas half of this wiring now WRITES.
 *
 * `useCanvasEditing` reaches `entities/canvas`'s edit mutation directly —
 * deliberately, rather than through an optional dependency this composition
 * root could forget, which is exactly how the canvas became a no-op the first
 * time. The provider is the price of that, and it is the same one every other
 * data-touching hook in this app is rendered under.
 */
function wrapper({ children }: { children: ReactNode }): ReturnType<typeof createElement> {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return createElement(QueryClientProvider, { client }, children);
}

function resetStores(): void {
  useEditorStateStore.setState({
    isEditingAgent: false,
    isEditingPipeline: false,
    isEditingToolkit: false,
    isEditingCanvas: false,
    isEditingArtifact: false,
    isAnyEditorOpen: false,
  });
  useNavBlockerStore.setState({ isBlockNav: false, isEditingAgent: false, isEditingPipeline: false, isEditingToolkit: false });
}

const AGENT: Participant = {
  id: '1',
  entityName: 'application',
  entityMeta: { id: '1', name: 'Agent One', projectId: 'proj-1' },
  entitySettings: { versionId: 'v1' },
};

const PIPELINE: Participant = {
  id: '2',
  entityName: 'pipeline',
  entityMeta: { id: '2', name: 'Pipeline Two' },
};

const TOOLKIT: Participant = {
  id: '25',
  entityName: 'toolkit',
  entityMeta: { id: '20', name: 'OpenAPI Echo', projectId: 'proj-1' },
  meta: { mcp: false },
};

describe('useChatWithEditors', () => {
  beforeEach(() => {
    resetStores();
  });

  it('starts with every editor closed', () => {
    const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });
    expect(result.current.isEditingAgent).toBe(false);
    expect(result.current.isEditingPipeline).toBe(false);
    expect(result.current.isEditingToolkit).toBe(false);
    expect(result.current.mutex.openEditingAlert).toBe(false);
  });

  it('handleShowAgentEditor flips isEditingAgent (via editorState) and populates agentForEditor with the real participant fields', () => {
    const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

    act(() => {
      result.current.handleShowAgentEditor(AGENT);
    });

    expect(result.current.isEditingAgent).toBe(true);
    expect(useEditorStateStore.getState().isEditingAgent).toBe(true);
    expect(useEditorStateStore.getState().isAnyEditorOpen).toBe(true);
    expect(result.current.agentForEditor).toEqual({
      id: '1',
      entity_meta: { id: '00000001-0000-4000-8001-000000000000', project_id: 'proj-1' },
      entity_settings: { version_id: 'v1' },
    });
  });

  it('editAgent.onCloseAgentEditor clears isEditingAgent back to false', () => {
    const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

    act(() => {
      result.current.handleShowAgentEditor(AGENT);
    });
    expect(result.current.isEditingAgent).toBe(true);

    act(() => {
      result.current.editAgent.onCloseAgentEditor();
    });

    expect(result.current.isEditingAgent).toBe(false);
    expect(useEditorStateStore.getState().isAnyEditorOpen).toBe(false);
  });

  it('handleShowToolkitEditor opens the near-chat toolkit editor with the toolkit identity', () => {
    const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

    act(() => {
      result.current.handleShowToolkitEditor(TOOLKIT);
    });

    expect(result.current.isEditingToolkit).toBe(true);
    expect(result.current.editToolkit.editingToolkit).toEqual({
      id: '25',
      isMCP: false,
      entity_meta: { id: '00000020-0000-4000-8001-000000000000', project_id: 'proj-1', name: 'OpenAPI Echo' },
      meta: { mcp: false },
    });
  });

  it('queues a second open while an editor is already open, then opens the queued one on confirm and closes the first', async () => {
    const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

    act(() => {
      result.current.handleShowAgentEditor(AGENT);
    });
    expect(result.current.isEditingAgent).toBe(true);

    act(() => {
      result.current.handleShowPipelineEditor(PIPELINE);
    });

    // Queued, not opened immediately — the agent editor is still open, the
    // pipeline editor is not, and the mutex's own confirm flag is up.
    expect(result.current.isEditingPipeline).toBe(false);
    expect(result.current.mutex.openEditingAlert).toBe(true);

    act(() => {
      result.current.mutex.onConfirmCloseEditor();
    });

    // `onConfirmCloseEditor` closes the current editor synchronously...
    expect(result.current.isEditingAgent).toBe(false);
    // ...and opens the queued one via a real `setTimeout(..., 0)` — `waitFor`
    // polls until it fires.
    await waitFor(() => {
      expect(result.current.isEditingPipeline).toBe(true);
    });
    expect(result.current.mutex.openEditingAlert).toBe(false);
  });

  describe('toolkitWriteDeps', () => {
    beforeEach(() => {
      configureGeneratedClient({ baseUrl: '/api/v2' });
    });
    afterEach(() => {
      resetGeneratedClient();
    });

    // Regression: these two deps used to be `rejectToolkitWrite` — a stub
    // rejecting with "no backend endpoint yet" that went stale once Phase 1c
    // made the generated operations real, so EVERY toolkit create/save from
    // chat failed by construction. Both must hit the real endpoints.
    it('createToolkit POSTs the real generated create endpoint and returns its body', async () => {
      const seen: { projectId?: string; body?: unknown } = {};
      server.use(
        http.post('/api/v2/elitea_core/tools/prompt_lib/:projectId', async ({ request, params }) => {
          seen.projectId = String(params['projectId']);
          seen.body = await request.json();
          return HttpResponse.json({ id: '77', type: 'github', name: 'GitHub' });
        }),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

      const created = await result.current.toolkitWriteDeps.createToolkit({ projectId: 'proj-1', type: 'github', settings: { key: 'v' } });

      expect(created).toMatchObject({ id: '77', type: 'github' });
      expect(seen.projectId).toBe('proj-1');
      expect(seen.body).toMatchObject({ type: 'github', settings: { key: 'v' } });
    });

    it('saveToolkit PUTs the real generated update endpoint', async () => {
      const seen: { toolId?: string } = {};
      server.use(
        http.put('/api/v2/elitea_core/tool/prompt_lib/:projectId/:toolId', ({ params }) => {
          seen.toolId = String(params['toolId']);
          return HttpResponse.json({ id: '77', type: 'github', name: 'GitHub renamed' });
        }),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

      const saved = await result.current.toolkitWriteDeps.saveToolkit({ projectId: 'proj-1', toolId: '77', type: 'github', name: 'GitHub renamed' });

      expect(saved).toMatchObject({ name: 'GitHub renamed' });
      expect(seen.toolId).toBe('77');
    });
  });

  /*
   * ARTIFACT is still an inert stub — no `ArtifactEditor` component exists in
   * this app at all. CANVAS is not: `onEditCanvas` now opens a real editor,
   * so the assertion for it moved from "does nothing" to "raises the flag".
   */
  it('the artifact editor stub is inert (no-op, no throw)', () => {
    const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

    expect(() => {
      act(() => {
        result.current.mutex.onEditArtifact({ id: 'a1' });
      });
    }).not.toThrow();
  });

  /*
   * Its own test, on a hook with NOTHING else open: the mutex queues an
   * editor behind whichever one is already up, so opening the canvas after
   * the artifact stub above would assert the queue rather than the canvas.
   */
  it('opens the canvas editor for real', () => {
    const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

    act(() => {
      // `(message, payload)` — the block is the SECOND argument.
      result.current.mutex.onEditCanvas({}, { codeBlock: 'print(1)', language: 'python', isBlock: true, canvasId: 'cv-1' });
    });
    expect(useEditorStateStore.getState().isEditingCanvas).toBe(true);
    expect(result.current.canvas.selectedCodeBlockInfo?.canvasId).toBe('cv-1');
  });

  /*
   * Issue #867: a freshly-created agent/pipeline/toolkit must reach the
   * conversation's participant list, not just its own editor. These assert
   * the SERVER call, not just that `onXCreated` resolves without throwing —
   * the same discriminator `M2b` (the "+" menu's existing-entity picker
   * journey) uses for the identical class of "the click could have done
   * nothing" defect.
   */
  describe('attaching a freshly-created entity as a participant', () => {
    beforeEach(() => {
      configureGeneratedClient({ baseUrl: '/api/v2' });
    });
    afterEach(() => {
      resetGeneratedClient();
    });

    it('agentCreation.onAgentCreated POSTs the new agent as an "application" participant', async () => {
      const seen: { url?: string; body?: unknown } = {};
      server.use(
        http.post('/api/v2/elitea_core/participants/prompt_lib/:projectId/:conversationId', async ({ request, params }) => {
          seen.url = `${String(params['projectId'])}/${String(params['conversationId'])}`;
          seen.body = await request.json();
          return HttpResponse.json([{ id: 'p1', entity_name: 'application', entity_meta: { id: '00000099-0000-4000-8001-000000000000' } }]);
        }),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

      await act(async () => {
        await result.current.agentCreation.onAgentCreated({ id: '99', name: 'New Agent', version_details: { id: 'v9' } });
      });

      expect(seen.url).toBe('proj-1/convo-1');
      // The NAME is part of the attach (#940 A12). Without it the rail draws a
      // nameless row: `entity_meta.name` is what the participant list labels a
      // row with and what `EditParticipantButton` builds its accessible name
      // from, so an entity created from chat could neither be recognised nor
      // re-opened — while the same entity added through the "+" menu's picker
      // could, because that path has always sent it.
      expect(seen.body).toEqual([
        {
          entity_name: 'application',
          entity_meta: { id: '00000099-0000-4000-8001-000000000000', name: 'New Agent' },
          entity_settings: { version_id: 'v9' },
        },
      ]);
    });

    it('agentCreation.onAgentCreated closes the editor so the chat returns to its default view (#1971)', async () => {
      server.use(
        http.post('/api/v2/elitea_core/participants/prompt_lib/:projectId/:conversationId', () =>
          HttpResponse.json([{ id: 'p1', entity_name: 'application', entity_meta: { id: '00000099-0000-4000-8001-000000000000' } }]),
        ),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });
      act(() => {
        result.current.editAgent.onShowAgentEditorCreator();
      });
      expect(result.current.isEditingAgent).toBe(true);

      await act(async () => {
        await result.current.agentCreation.onAgentCreated({ id: '99', name: 'New Agent', version_details: { id: 'v9' } });
      });

      expect(result.current.isEditingAgent).toBe(false);
      expect(result.current.editAgent.editingAgent).toBeNull();
      expect(result.current.editAgent.isCreateMode).toBe(false);
    });

    it('toolkitCreation.onToolkitCreated POSTs the new toolkit as a "toolkit" participant', async () => {
      const seen: { body?: unknown } = {};
      server.use(
        http.post('/api/v2/elitea_core/participants/prompt_lib/:projectId/:conversationId', async ({ request }) => {
          seen.body = await request.json();
          return HttpResponse.json([{ id: 'p2', entity_name: 'toolkit', entity_meta: { id: '00000055-0000-4000-8001-000000000000' } }]);
        }),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

      await act(async () => {
        await result.current.toolkitCreation.onToolkitCreated({ id: '55', name: 'New Toolkit', version_details: { id: 'v5' } });
      });

      expect(seen.body).toEqual([
        {
          entity_name: 'toolkit',
          entity_meta: { id: '00000055-0000-4000-8001-000000000000', name: 'New Toolkit' },
          entity_settings: { version_id: 'v5' },
        },
      ]);
    });

    // Issue 3536: the attach sent `version_id` alone, which a toolkit create response does not carry, so a Remote MCP
    // made from "+" > Create MCP was stored with empty settings and the participants rail crashed on it.
    it('attaches a created Remote MCP with its toolkit_type and server URL', async () => {
      const seen: { body?: unknown } = {};
      server.use(
        http.post('/api/v2/elitea_core/participants/prompt_lib/:projectId/:conversationId', async ({ request }) => {
          seen.body = await request.json();
          return HttpResponse.json([{ id: 'p4', entity_name: 'toolkit', entity_meta: { id: '00000028-0000-4000-8001-000000000000' } }]);
        }),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

      await act(async () => {
        await result.current.toolkitCreation.onToolkitCreated({ id: '28', type: 'mcp', name: 'qa5-wiki', settings: { url: 'https://mcp.deepwiki.com/mcp' } });
      });

      expect(seen.body).toEqual([
        {
          entity_name: 'toolkit',
          entity_meta: { id: '00000028-0000-4000-8001-000000000000', name: 'qa5-wiki' },
          entity_settings: { toolkit_type: 'mcp', mcp_server_url: 'https://mcp.deepwiki.com/mcp' },
        },
      ]);
    });

    it('pipelineCreation.onPipelineCreated POSTs the new pipeline as an "application" participant', async () => {
      const seen: { body?: unknown } = {};
      server.use(
        http.post('/api/v2/elitea_core/participants/prompt_lib/:projectId/:conversationId', async ({ request }) => {
          seen.body = await request.json();
          return HttpResponse.json([{ id: 'p3', entity_name: 'application', entity_meta: { id: '00000033-0000-4000-8001-000000000000' } }]);
        }),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });

      act(() => {
        result.current.pipelineCreation.onPipelineCreated({ id: '33', name: 'New Pipeline', version_details: { id: 'v3' } });
      });

      await waitFor(() => expect(seen.body).toBeDefined());
      expect(seen.body).toEqual([
        {
          entity_name: 'application',
          entity_meta: { id: '00000033-0000-4000-8001-000000000000', name: 'New Pipeline' },
          entity_settings: { agent_type: 'pipeline', version_id: 'v3' },
        },
      ]);
    });

    it('skips the attach (does not throw) when there is no conversation yet', async () => {
      let called = false;
      server.use(
        http.post('/api/v2/elitea_core/participants/prompt_lib/:projectId/:conversationId', () => {
          called = true;
          return HttpResponse.json([]);
        }),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: undefined }), { wrapper });

      await act(async () => {
        await result.current.agentCreation.onAgentCreated({ id: '1', name: 'A', version_details: { id: 'v1' } });
      });

      expect(called).toBe(false);
    });
  });
  // Issues 3361 and 3395: a created agent or pipeline goes to the chat box, which picks it like a "+"-menu row, so it
  // is attached (creating the conversation of a draft chat first) and becomes the active participant. These fail
  // when the creation only POSTs onto an existing conversation and leaves the active participant alone.
  describe('handing a freshly-created entity to the chat (issues 3361, 3395)', () => {
    it('delivers a created agent to the chat box as an agent selection, with the chat project, and posts nothing itself', async () => {
      let posted = false;
      server.use(
        http.post('/api/v2/elitea_core/participants/prompt_lib/:projectId/:conversationId', () => {
          posted = true;
          return HttpResponse.json([]);
        }),
      );
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: undefined }), { wrapper });
      const handler = vi.fn();
      result.current.createdParticipants.register(handler);

      await act(async () => {
        await result.current.agentCreation.onAgentCreated({ id: '99', name: 'New Agent', version_details: { id: 'v9' } });
      });

      expect(handler).toHaveBeenCalledWith(
        expect.objectContaining({ participantType: 'application', id: '99', name: 'New Agent', project_id: 'proj-1', version_details: { id: 'v9' } }),
      );
      expect(posted).toBe(false);
    });

    it('delivers a created MCP as a toolkit selection carrying its type and settings (issue 3536)', async () => {
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });
      const handler = vi.fn();
      result.current.createdParticipants.register(handler);

      await act(async () => {
        await result.current.toolkitCreation.onToolkitCreated({ id: '28', type: 'mcp', name: 'qa5-wiki', settings: { url: 'https://mcp.deepwiki.com/mcp' } });
      });

      expect(handler).toHaveBeenCalledWith(
        expect.objectContaining({ participantType: 'toolkit', id: '28', type: 'mcp', project_id: 'proj-1', settings: { url: 'https://mcp.deepwiki.com/mcp' } }),
      );
    });

    it('delivers a created pipeline as a pipeline selection carrying its version', () => {
      const { result } = renderHook(() => useChatWithEditors({ projectId: 'proj-1', conversationId: 'convo-1' }), { wrapper });
      const handler = vi.fn();
      result.current.createdParticipants.register(handler);

      act(() => {
        result.current.pipelineCreation.onPipelineCreated({ id: '33', name: 'New Pipeline', version_details: { id: 'v3' } });
      });

      expect(handler).toHaveBeenCalledWith({
        participantType: 'pipeline',
        id: '33',
        name: 'New Pipeline',
        project_id: 'proj-1',
        agent_type: 'pipeline',
        entity_settings: { agent_type: 'pipeline', version_id: 'v3' },
      });
    });
  });
});
