import { waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  getGetApplicationVersionDetailMockHandler,
} from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import type { ApplicationCreatedResponse, ApplicationVersionDetail } from '@/shared/api/generated/model';

import type { usePipelineEditorCreate } from '../lib/usePipelineEditorCreate';
import { usePipelineEditorStore } from '../model/pipelineEditorStore';
import { usePipelineYamlStore } from '../model/pipelineYamlStore';
import { renderHookWithProviders } from '../__tests__/testUtils';
import {
  usePipelineConversationStartersSync,
  usePipelineEditorActions,
  usePipelineEditorHandle,
  usePipelineIdentityReset,
  usePipelineVersionQuery,
  usePipelineVersionSync,
} from './usePipelineEditorLifecycle';

const BASE = '/api/v2';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  usePipelineYamlStore.setState({
    yamlCode: '',
    yamlJsonObject: {},
    initYamlCode: '',
    initYamlJsonObject: {},
    resetFlag: false,
    layoutVersion: undefined,
  });
  usePipelineEditorStore.setState({ nodes: [], edges: [], stateValidationErrors: {} });
});

afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

function makeVersionDetail(overrides: Partial<ApplicationVersionDetail> = {}): ApplicationVersionDetail {
  return {
    id: '00000007-0000-4000-8001-000000000000',
    application_id: '00000003-0000-4000-8001-000000000000',
    name: 'v1',
    status: 'draft',
    ...overrides,
  };
}

describe('usePipelineVersionQuery', () => {
  it('fetches nothing (both endpoints disabled) when isVisible is false', async () => {
    server.use(
      getGetApplicationVersionDetailMockHandler(() => {
        throw new Error('should not be called');
      }),
    );
    const { result } = renderHookWithProviders(() =>
      usePipelineVersionQuery({
        projectId: 'p1',
        pipelineId: '00000003-0000-4000-8001-000000000000',
        versionId: '00000007-0000-4000-8001-000000000000',
        isVisible: false,
        isCreateMode: false,
        isPublishedPipeline: false,
      }),
    );
    await waitFor(() => expect(result.current.versionDetails).toBeUndefined());
  });

  it('fetches the private endpoint when visible, not create mode, and not published', async () => {
    server.use(getGetApplicationVersionDetailMockHandler(makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', name: 'private-version' })));
    const { result } = renderHookWithProviders(() =>
      usePipelineVersionQuery({
        projectId: 'p1',
        pipelineId: '00000003-0000-4000-8001-000000000000',
        versionId: '00000007-0000-4000-8001-000000000000',
        isVisible: true,
        isCreateMode: false,
        isPublishedPipeline: false,
      }),
    );
    await waitFor(() => expect(result.current.versionDetails?.name).toBe('private-version'));
  });

  it('fetches the public endpoint (and unwraps version_details) when isPublishedPipeline is true', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/public_application/prompt_lib/:applicationId`, () =>
        HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', name: 'public app', description: 'd', version_details: makeVersionDetail({ id: '00000009-0000-4000-8001-000000000000', name: 'public-version' }) }),
      ),
    );
    const { result } = renderHookWithProviders(() =>
      usePipelineVersionQuery({
        projectId: 'p1',
        pipelineId: '00000003-0000-4000-8001-000000000000',
        versionId: '00000009-0000-4000-8001-000000000000',
        isVisible: true,
        isCreateMode: false,
        isPublishedPipeline: true,
      }),
    );
    await waitFor(() => expect(result.current.versionDetails?.name).toBe('public-version'));
  });

  it('does not fetch either endpoint in create mode', async () => {
    let calls = 0;
    server.use(
      getGetApplicationVersionDetailMockHandler(() => {
        calls += 1;
        return makeVersionDetail();
      }),
      http.get(`${BASE}/elitea_core/public_application/prompt_lib/:applicationId`, () => {
        calls += 1;
        return HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', name: 'x', description: '', version_details: makeVersionDetail() });
      }),
    );
    renderHookWithProviders(() =>
      usePipelineVersionQuery({
        projectId: 'p1',
        pipelineId: '00000003-0000-4000-8001-000000000000',
        versionId: '00000007-0000-4000-8001-000000000000',
        isVisible: true,
        isCreateMode: true,
        isPublishedPipeline: false,
      }),
    );
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(calls).toBe(0);
  });

  it('surfaces the public query error when isPublishedPipeline is true', async () => {
    server.use(http.get(`${BASE}/elitea_core/public_application/prompt_lib/:applicationId`, () => HttpResponse.json({ error: 'nope' }, { status: 404 })));
    const { result } = renderHookWithProviders(() =>
      usePipelineVersionQuery({
        projectId: 'p1',
        pipelineId: '00000003-0000-4000-8001-000000000000',
        versionId: '00000007-0000-4000-8001-000000000000',
        isVisible: true,
        isCreateMode: false,
        isPublishedPipeline: true,
      }),
    );
    await waitFor(() => expect(result.current.fetchError).toBeTruthy());
  });

  it('surfaces the private query error when isPublishedPipeline is false', async () => {
    server.use(http.get(`${BASE}/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId`, () => HttpResponse.json({ error: 'nope' }, { status: 404 })));
    const { result } = renderHookWithProviders(() =>
      usePipelineVersionQuery({
        projectId: 'p1',
        pipelineId: '00000003-0000-4000-8001-000000000000',
        versionId: '00000007-0000-4000-8001-000000000000',
        isVisible: true,
        isCreateMode: false,
        isPublishedPipeline: false,
      }),
    );
    await waitFor(() => expect(result.current.fetchError).toBeTruthy());
  });

  it('refetchPrivate() re-runs the private query without throwing', async () => {
    let calls = 0;
    server.use(
      getGetApplicationVersionDetailMockHandler(() => {
        calls += 1;
        return makeVersionDetail({ name: `call-${calls}` });
      }),
    );
    const { result } = renderHookWithProviders(() =>
      usePipelineVersionQuery({
        projectId: 'p1',
        pipelineId: '00000003-0000-4000-8001-000000000000',
        versionId: '00000007-0000-4000-8001-000000000000',
        isVisible: true,
        isCreateMode: false,
        isPublishedPipeline: false,
      }),
    );
    await waitFor(() => expect(result.current.versionDetails?.name).toBe('call-1'));
    result.current.refetchPrivate();
    await waitFor(() => expect(result.current.versionDetails?.name).toBe('call-2'));
  });
});

describe('usePipelineIdentityReset', () => {
  it('calls onReset and resets both zustand stores on mount, and again when pipelineEntityId changes', () => {
    usePipelineEditorStore.setState({ nodes: [{ id: 'n1', type: 'agent', position: { x: 0, y: 0 }, data: {} }], edges: [] });
    const onReset = vi.fn();

    const { rerender } = renderHookWithProviders(({ id }: { id: string | undefined }) =>
      usePipelineIdentityReset({ isCreateMode: false, pipelineEntityId: id, onReset }),
      undefined,
      { initialProps: { id: '00000001-0000-4000-8001-000000000000' } },
    );

    expect(onReset).toHaveBeenCalledTimes(1);
    expect(usePipelineEditorStore.getState().nodes).toEqual([]);

    usePipelineEditorStore.setState({ nodes: [{ id: 'n2', type: 'agent', position: { x: 0, y: 0 }, data: {} }], edges: [] });
    rerender({ id: '00000002-0000-4000-8001-000000000000' });

    expect(onReset).toHaveBeenCalledTimes(2);
    expect(usePipelineEditorStore.getState().nodes).toEqual([]);
  });

  it('does not re-run the reset effect when isCreateMode/pipelineEntityId are unchanged across a rerender', () => {
    const onReset = vi.fn();
    const { rerender } = renderHookWithProviders(({ id }: { id: string | undefined }) =>
      usePipelineIdentityReset({ isCreateMode: false, pipelineEntityId: id, onReset }),
      undefined,
      { initialProps: { id: '00000001-0000-4000-8001-000000000000' } },
    );
    expect(onReset).toHaveBeenCalledTimes(1);
    rerender({ id: '00000001-0000-4000-8001-000000000000' });
    expect(onReset).toHaveBeenCalledTimes(1);
  });
});

describe('usePipelineVersionSync', () => {
  it('does nothing in create mode', () => {
    renderHookWithProviders(() =>
      usePipelineVersionSync({ isCreateMode: true, versionDetails: makeVersionDetail({ instructions: 'nodes: []' }), versionId: '00000007-0000-4000-8001-000000000000' }),
    );
    expect(usePipelineYamlStore.getState().yamlCode).toBe('');
  });

  it('does nothing when the version id does not match the current versionId', () => {
    renderHookWithProviders(() =>
      usePipelineVersionSync({ isCreateMode: false, versionDetails: makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions: 'nodes: []' }), versionId: '00000999-0000-4000-8001-000000000000' }),
    );
    expect(usePipelineYamlStore.getState().yamlCode).toBe('');
  });

  it('parses valid YAML instructions, lays out the graph, and initializes both stores', () => {
    const instructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n';
    renderHookWithProviders(() =>
      usePipelineVersionSync({ isCreateMode: false, versionDetails: makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions }), versionId: '00000007-0000-4000-8001-000000000000' }),
    );

    expect(usePipelineYamlStore.getState().yamlCode).toBe(instructions);
    expect(usePipelineYamlStore.getState().yamlJsonObject).toEqual({ nodes: [{ id: 'entry_point', type: 'entry_point' }] });
  });

  it('silently no-ops on invalid (unparsable) YAML', () => {
    renderHookWithProviders(() =>
      usePipelineVersionSync({ isCreateMode: false, versionDetails: makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions: '{{{not: valid: yaml' }), versionId: '00000007-0000-4000-8001-000000000000' }),
    );
    expect(usePipelineYamlStore.getState().yamlCode).toBe('');
  });

  it('re-uses saved node positions from pipeline_settings.nodes when present', () => {
    const instructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n';
    renderHookWithProviders(() =>
      usePipelineVersionSync({
        isCreateMode: false,
        versionDetails: makeVersionDetail({
          id: '00000007-0000-4000-8001-000000000000',
          instructions,
          pipeline_settings: { nodes: [{ id: 'entry_point', position: { x: 42, y: 99 } }] },
        }),
        versionId: '00000007-0000-4000-8001-000000000000',
      }),
    );
    expect(usePipelineYamlStore.getState().yamlCode).toBe(instructions);
  });

  it('ignores a non-array pipeline_settings.nodes value (defensive readSavedNodes narrowing)', () => {
    const instructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n';
    renderHookWithProviders(() =>
      usePipelineVersionSync({
        isCreateMode: false,
        versionDetails: makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions, pipeline_settings: { nodes: 'not-an-array' as unknown as never } }),
        versionId: '00000007-0000-4000-8001-000000000000',
      }),
    );
    expect(usePipelineYamlStore.getState().yamlCode).toBe(instructions);
  });

  it('does not re-initialize when versionDetails.instructions is unchanged on rerender', () => {
    const instructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n';
    const versionDetails = makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions });

    const { rerender } = renderHookWithProviders(
      ({ vd }: { vd: ApplicationVersionDetail }) => usePipelineVersionSync({ isCreateMode: false, versionDetails: vd, versionId: '00000007-0000-4000-8001-000000000000' }),
      undefined,
      { initialProps: { vd: versionDetails } },
    );

    // Mark the store dirty in a way `resetPipelineEditor` would clear, to detect a second run.
    usePipelineEditorStore.getState().setNodes([{ id: 'manual', type: 'agent', position: { x: 1, y: 1 }, data: {} }]);

    rerender({ vd: { ...versionDetails } });

    // Same `instructions` string -> guarded, so the manual node survives untouched.
    expect(usePipelineEditorStore.getState().nodes).toEqual([{ id: 'manual', type: 'agent', position: { x: 1, y: 1 }, data: {} }]);
  });

  it('treats a missing versionDetails.id as a no-op', () => {
    renderHookWithProviders(() =>
      usePipelineVersionSync({ isCreateMode: false, versionDetails: undefined, versionId: '00000007-0000-4000-8001-000000000000' }),
    );
    expect(usePipelineYamlStore.getState().yamlCode).toBe('');
  });

  it("forwards THIS pipeline's own pipeline_settings.layout_version into the store, not left at the store's stale/initial value", () => {
    const instructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n';
    renderHookWithProviders(() =>
      usePipelineVersionSync({
        isCreateMode: false,
        versionDetails: makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions, pipeline_settings: { layout_version: '1.0' } }),
        versionId: '00000007-0000-4000-8001-000000000000',
      }),
    );
    expect(usePipelineYamlStore.getState().layoutVersion).toBe('1.0');
  });

  it('defaults layoutVersion to "" (never-equal, always-migrate sentinel) when pipeline_settings.layout_version is missing or non-string', () => {
    const instructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n';
    renderHookWithProviders(() =>
      usePipelineVersionSync({
        isCreateMode: false,
        versionDetails: makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions, pipeline_settings: { layout_version: 42 as unknown as never } }),
        versionId: '00000007-0000-4000-8001-000000000000',
      }),
    );
    expect(usePipelineYamlStore.getState().layoutVersion).toBe('');
  });

  it("regression: a stale second pipeline opened after an up-to-date one does not inherit the FIRST pipeline's layoutVersion (the session-global-leak bug)", () => {
    const upToDateInstructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n';
    const { rerender } = renderHookWithProviders(
      ({ vd, versionId }: { vd: ApplicationVersionDetail; versionId: string }) => usePipelineVersionSync({ isCreateMode: false, versionDetails: vd, versionId }),
      undefined,
      {
        initialProps: {
          vd: makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions: upToDateInstructions, pipeline_settings: { layout_version: '1.0' } }),
          versionId: '00000007-0000-4000-8001-000000000000',
        },
      },
    );
    expect(usePipelineYamlStore.getState().layoutVersion).toBe('1.0');

    // A DIFFERENT (stale, no saved layout_version) pipeline loads next, in the same session/store.
    const staleInstructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n    extra: true\n';
    rerender({ vd: makeVersionDetail({ id: '00000008-0000-4000-8001-000000000000', instructions: staleInstructions }), versionId: '00000008-0000-4000-8001-000000000000' });

    // Must reflect the NEW pipeline's own (missing) layout_version, not the previous pipeline's '1.0'.
    expect(usePipelineYamlStore.getState().layoutVersion).toBe('');
  });

  it('does not re-run (and so does not touch layoutVersion) when versionDetails.instructions is unchanged on rerender', () => {
    const instructions = 'nodes:\n  - id: entry_point\n    type: entry_point\n';
    const versionDetails = makeVersionDetail({ id: '00000007-0000-4000-8001-000000000000', instructions, pipeline_settings: { layout_version: '1.0' } });

    const { rerender } = renderHookWithProviders(
      ({ vd }: { vd: ApplicationVersionDetail }) => usePipelineVersionSync({ isCreateMode: false, versionDetails: vd, versionId: '00000007-0000-4000-8001-000000000000' }),
      undefined,
      { initialProps: { vd: versionDetails } },
    );
    expect(usePipelineYamlStore.getState().layoutVersion).toBe('1.0');

    usePipelineYamlStore.getState().setLayoutVersion('manually-set');
    rerender({ vd: { ...versionDetails } });

    // Same `instructions` string -> guarded, so the manually-set value survives untouched.
    expect(usePipelineYamlStore.getState().layoutVersion).toBe('manually-set');
  });
});

describe('usePipelineEditorHandle', () => {
  function makeRef(overrides: Partial<{ onRcvAgentEvent: (event: unknown) => void; deleteAllRunNodes: () => void; onStopRun: () => void }> = {}) {
    return {
      current: {
        onRcvAgentEvent: vi.fn(),
        deleteAllRunNodes: vi.fn(),
        onStopRun: vi.fn(),
        ...overrides,
      },
    };
  }

  it('forwards onRcvAgentEvent only when activeParticipantId matches pipelineId', () => {
    const editorPanelRef = makeRef();
    const { result, rerender } = renderHookWithProviders(
      ({ activeParticipantId }: { activeParticipantId: string | undefined }) =>
        usePipelineEditorHandle({ editorPanelRef, pipelineId: '00000005-0000-4000-8001-000000000000', activeParticipantId, stopRunOnNodeStop: vi.fn() }),
      undefined,
      { initialProps: { activeParticipantId: '00000009-0000-4000-8001-000000000000' } },
    );

    result.current.onRcvAgentEvent({ type: 'x' });
    expect(editorPanelRef.current.onRcvAgentEvent).not.toHaveBeenCalled();

    rerender({ activeParticipantId: '00000005-0000-4000-8001-000000000000' });
    result.current.onRcvAgentEvent({ type: 'x' });
    expect(editorPanelRef.current.onRcvAgentEvent).toHaveBeenCalledWith({ type: 'x' });
  });

  it('deleteAllRunNodes forwards to the ref', () => {
    const editorPanelRef = makeRef();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorHandle({ editorPanelRef, pipelineId: '00000005-0000-4000-8001-000000000000', activeParticipantId: '00000005-0000-4000-8001-000000000000', stopRunOnNodeStop: vi.fn() }),
    );
    result.current.deleteAllRunNodes();
    expect(editorPanelRef.current.deleteAllRunNodes).toHaveBeenCalledTimes(1);
  });

  it('onStopRun(true) (chat) calls the ref onStopRun', () => {
    const editorPanelRef = makeRef();
    const stopRunOnNodeStop = vi.fn();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorHandle({ editorPanelRef, pipelineId: '00000005-0000-4000-8001-000000000000', activeParticipantId: '00000005-0000-4000-8001-000000000000', stopRunOnNodeStop }),
    );
    result.current.onStopRun(true);
    expect(editorPanelRef.current.onStopRun).toHaveBeenCalledTimes(1);
    expect(stopRunOnNodeStop).not.toHaveBeenCalled();
  });

  it('onStopRun(false) (node) calls stopRunOnNodeStop(true) instead', () => {
    const editorPanelRef = makeRef();
    const stopRunOnNodeStop = vi.fn();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorHandle({ editorPanelRef, pipelineId: '00000005-0000-4000-8001-000000000000', activeParticipantId: '00000005-0000-4000-8001-000000000000', stopRunOnNodeStop }),
    );
    result.current.onStopRun(false);
    expect(editorPanelRef.current.onStopRun).not.toHaveBeenCalled();
    expect(stopRunOnNodeStop).toHaveBeenCalledWith(true);
  });

  it('onStopRun(false) does not throw when stopRunOnNodeStop is undefined', () => {
    const editorPanelRef = makeRef();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorHandle({ editorPanelRef, pipelineId: '00000005-0000-4000-8001-000000000000', activeParticipantId: '00000005-0000-4000-8001-000000000000', stopRunOnNodeStop: undefined }),
    );
    expect(() => result.current.onStopRun(false)).not.toThrow();
  });
});

function makeCreate(overrides: Partial<ReturnType<typeof usePipelineEditorCreate>> = {}): ReturnType<typeof usePipelineEditorCreate> {
  return {
    values: { name: 'n', description: 'd', version_details: { instructions: '', welcome_message: '', tags: [], variables: [], meta: { step_limit: 25 } } },
    onFieldChange: vi.fn(),
    submit: vi.fn(),
    isCreating: false,
    error: null,
    ...overrides,
  };
}

describe('usePipelineEditorActions', () => {
  it('handleCreateSubmit calls onPipelineCreated with the participantType tag when create.submit() resolves a result', async () => {
    const created: ApplicationCreatedResponse = {
      id: '00000001-0000-4000-8001-000000000000',
      name: 'n',
      description: 'd',
      type: 'interface',
      icon: '',
      owner_id: 'u1',
      created_at: '2026-01-01T00:00:00Z',
    };
    const submit = vi.fn().mockResolvedValue(created);
    const onPipelineCreated = vi.fn();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: true,
        pipelineEntityId: undefined,
        create: makeCreate({ submit }),
        onPipelineCreated,
        onPipelineSaved: undefined,
        onAttachmentToolChange: undefined,
        refetchPrivate: vi.fn(),
        setIsDirty: vi.fn(),
        setIsYamlDirty: vi.fn(),
      }),
    );

    await result.current.handleCreateSubmit();
    expect(onPipelineCreated).toHaveBeenCalledWith(expect.objectContaining({ id: '00000001-0000-4000-8001-000000000000', participantType: 'pipeline' }));
  });

  it('handleCreateSubmit does not call onPipelineCreated when create.submit() resolves undefined', async () => {
    const submit = vi.fn().mockResolvedValue(undefined);
    const onPipelineCreated = vi.fn();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: true,
        pipelineEntityId: undefined,
        create: makeCreate({ submit }),
        onPipelineCreated,
        onPipelineSaved: undefined,
        onAttachmentToolChange: undefined,
        refetchPrivate: vi.fn(),
        setIsDirty: vi.fn(),
        setIsYamlDirty: vi.fn(),
      }),
    );

    await result.current.handleCreateSubmit();
    expect(onPipelineCreated).not.toHaveBeenCalled();
  });

  it('handleDiscard resets dirty flags and both zustand stores', () => {
    usePipelineEditorStore.setState({ nodes: [{ id: 'n', type: 'agent', position: { x: 0, y: 0 }, data: {} }], edges: [] });
    const setIsDirty = vi.fn();
    const setIsYamlDirty = vi.fn();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: false,
        pipelineEntityId: '00000001-0000-4000-8001-000000000000',
        create: makeCreate(),
        onPipelineCreated: undefined,
        onPipelineSaved: undefined,
        onAttachmentToolChange: undefined,
        refetchPrivate: vi.fn(),
        setIsDirty,
        setIsYamlDirty,
      }),
    );

    result.current.handleDiscard();
    expect(setIsDirty).toHaveBeenCalledWith(false);
    expect(setIsYamlDirty).toHaveBeenCalledWith(false);
    expect(usePipelineEditorStore.getState().nodes).toEqual([]);
  });

  it('handleSaveSuccess resets dirty flags and forwards to onAttachmentToolChange/onPipelineSaved', () => {
    const setIsDirty = vi.fn();
    const setIsYamlDirty = vi.fn();
    const onAttachmentToolChange = vi.fn();
    const onPipelineSaved = vi.fn();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: false,
        pipelineEntityId: '00000005-0000-4000-8001-000000000000',
        create: makeCreate(),
        onPipelineCreated: undefined,
        onPipelineSaved,
        onAttachmentToolChange,
        refetchPrivate: vi.fn(),
        setIsDirty,
        setIsYamlDirty,
      }),
    );

    result.current.handleSaveSuccess({ some: 'data' });
    expect(setIsDirty).toHaveBeenCalledWith(false);
    expect(setIsYamlDirty).toHaveBeenCalledWith(false);
    expect(onAttachmentToolChange).toHaveBeenCalledWith('00000005-0000-4000-8001-000000000000');
    expect(onPipelineSaved).toHaveBeenCalledWith({ some: 'data' });
  });

  it('handleSaveSuccess does not throw when the optional callbacks are undefined', () => {
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: false,
        pipelineEntityId: '00000005-0000-4000-8001-000000000000',
        create: makeCreate(),
        onPipelineCreated: undefined,
        onPipelineSaved: undefined,
        onAttachmentToolChange: undefined,
        refetchPrivate: vi.fn(),
        setIsDirty: vi.fn(),
        setIsYamlDirty: vi.fn(),
      }),
    );
    expect(() => result.current.handleSaveSuccess({})).not.toThrow();
  });

  it('handleAttachmentToolChange refetches when not in create mode', () => {
    const onAttachmentToolChange = vi.fn();
    const refetchPrivate = vi.fn();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: false,
        pipelineEntityId: '00000005-0000-4000-8001-000000000000',
        create: makeCreate(),
        onPipelineCreated: undefined,
        onPipelineSaved: undefined,
        onAttachmentToolChange,
        refetchPrivate,
        setIsDirty: vi.fn(),
        setIsYamlDirty: vi.fn(),
      }),
    );
    result.current.handleAttachmentToolChange();
    expect(onAttachmentToolChange).toHaveBeenCalledWith('00000005-0000-4000-8001-000000000000');
    expect(refetchPrivate).toHaveBeenCalledTimes(1);
  });

  it('handleAttachmentToolChange does not refetch in create mode', () => {
    const refetchPrivate = vi.fn();
    const { result } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: true,
        pipelineEntityId: undefined,
        create: makeCreate(),
        onPipelineCreated: undefined,
        onPipelineSaved: undefined,
        onAttachmentToolChange: undefined,
        refetchPrivate,
        setIsDirty: vi.fn(),
        setIsYamlDirty: vi.fn(),
      }),
    );
    result.current.handleAttachmentToolChange();
    expect(refetchPrivate).not.toHaveBeenCalled();
  });

  it('canSaveCreate is true for valid create.values and false when name/description are blank', () => {
    const { result: valid } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: true,
        pipelineEntityId: undefined,
        create: makeCreate(),
        onPipelineCreated: undefined,
        onPipelineSaved: undefined,
        onAttachmentToolChange: undefined,
        refetchPrivate: vi.fn(),
        setIsDirty: vi.fn(),
        setIsYamlDirty: vi.fn(),
      }),
    );
    expect(valid.current.canSaveCreate).toBe(true);

    const { result: invalid } = renderHookWithProviders(() =>
      usePipelineEditorActions({
        isCreateMode: true,
        pipelineEntityId: undefined,
        create: makeCreate({ values: { name: '', description: '', version_details: { instructions: '', welcome_message: '', tags: [], variables: [], meta: { step_limit: 25 } } } }),
        onPipelineCreated: undefined,
        onPipelineSaved: undefined,
        onAttachmentToolChange: undefined,
        refetchPrivate: vi.fn(),
        setIsDirty: vi.fn(),
        setIsYamlDirty: vi.fn(),
      }),
    );
    expect(invalid.current.canSaveCreate).toBe(false);
  });
});

describe('usePipelineConversationStartersSync', () => {
  it('calls the provided useConversationStartersSync hook with onConversationStartersChange', () => {
    const useConversationStartersSync = vi.fn();
    const onConversationStartersChange = vi.fn();
    renderHookWithProviders(() => usePipelineConversationStartersSync(useConversationStartersSync, onConversationStartersChange));
    expect(useConversationStartersSync).toHaveBeenCalledWith(onConversationStartersChange);
  });

  it('does not throw when useConversationStartersSync is undefined (falls back to the no-op)', () => {
    expect(() => {
      renderHookWithProviders(() => usePipelineConversationStartersSync(undefined, vi.fn()));
    }).not.toThrow();
  });
});
