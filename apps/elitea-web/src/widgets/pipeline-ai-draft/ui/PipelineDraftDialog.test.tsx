import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import type { ReactElement } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { usePublishSelectedNodeIds } from '@/features/pipelines/model/flowNodeSelectorStore';
import { usePipelineYamlStore } from '@/features/pipelines/model/pipelineYamlStore';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { sha256Hex } from '../model/pipelineDraft';
import { AGENT_REACH, CODE_REACH, DRAFT_YAML, SAVED_YAML, pipelineDraft } from '../test/pipelineDraftFixtures';
import { completeFrame, errorFrame, sse, tokenFrame } from '../test/pipelineDraftStream';
import { PipelineDraftDialog, type PipelineDraftDialogProps } from './PipelineDraftDialog';

/**
 * Build with AI and Edit with AI of a pipeline (ADR-0037 amendment 1), through
 * the dialog and the real draft routes' wire shapes (msw): the review and its
 * acknowledgements, Apply to Editor as a change of the unsaved buffer only,
 * and one clear state for each refusal.
 */
const BUILD_STREAM = '*/elitea_core/generate_pipeline_draft_stream/prompt_lib/:projectId';
const BUILD_ONCE = '*/elitea_core/generate_pipeline_draft/prompt_lib/:projectId';
const EDIT_STREAM = '*/elitea_core/edit_pipeline_draft_stream/prompt_lib/:projectId';
const EDIT = { applicationId: 'a1', versionId: 'v1', savedInstructions: SAVED_YAML };

const refusal = (status: number, code: string, extra: Record<string, unknown> = {}) => HttpResponse.json({ error: `refused ${code}`, code, ...extra }, { status });

function renderDialog(props: Partial<PipelineDraftDialogProps> = {}): { onClose: ReturnType<typeof vi.fn>; onApplied: ReturnType<typeof vi.fn> } {
  const onClose = vi.fn();
  const onApplied = vi.fn();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  renderWithTheme(
    (
      <QueryClientProvider client={queryClient}>
        <PipelineDraftDialog open onClose={onClose} onApplied={onApplied} projectId="p1" mode="build" {...props} />
      </QueryClientProvider>
    ) as ReactElement,
  );
  return { onClose, onApplied };
}

function ask(text: string): void {
  fireEvent.change(screen.getByLabelText('Your request'), { target: { value: text } });
  fireEvent.click(screen.getByTestId('draft-generate'));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  usePipelineYamlStore.setState({ yamlCode: SAVED_YAML, initYamlCode: SAVED_YAML, yamlJsonObject: {}, resetFlag: false });
});

afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

describe('PipelineDraftDialog, Build with AI', () => {
  it('blocks Apply to Editor until every reach item is ticked, with none ticked to begin with, and applies to the unsaved buffer only', async () => {
    const requests: string[] = [];
    server.use(
      http.post(BUILD_STREAM, ({ request }) => {
        requests.push(`${request.method} ${new URL(request.url).pathname}`);
        return sse([tokenFrame('{"nodes"'), completeFrame(pipelineDraft({ reach: [CODE_REACH, AGENT_REACH] }))]);
      }),
    );
    const { onClose, onApplied } = renderDialog();
    ask('A pipeline that runs a script');

    const apply = await screen.findByTestId('draft-apply');
    expect(apply).toBeDisabled();
    const boxes = screen.getAllByRole('checkbox');
    for (const box of boxes) expect(box).not.toBeChecked();
    fireEvent.click(boxes[0] as HTMLElement);
    expect(apply).toBeDisabled();
    expect(screen.getByText('Tick every item above to continue.')).toBeInTheDocument();
    fireEvent.click(boxes[1] as HTMLElement);
    expect(apply).toBeEnabled();

    fireEvent.click(apply);
    // The unsaved buffer holds the draft; the saved snapshot is untouched; the canvas is told to rebuild.
    const store = usePipelineYamlStore.getState();
    expect(store.yamlCode).toBe(DRAFT_YAML);
    expect(store.initYamlCode).toBe(SAVED_YAML);
    expect(store.resetFlag).toBe(true);
    expect(onApplied).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
    // One request, the draft itself: nothing was saved.
    expect(requests).toEqual(['POST /api/v2/elitea_core/generate_pipeline_draft_stream/prompt_lib/p1']);
  });

  it('allows Apply at once for a draft with an empty reach list', async () => {
    server.use(http.post(BUILD_STREAM, () => sse([completeFrame(pipelineDraft())])));
    renderDialog();
    ask('A plain pipeline');
    expect(await screen.findByTestId('draft-apply')).toBeEnabled();
  });

  it('keeps the buffer and says so when the editor cannot read the draft', async () => {
    server.use(http.post(BUILD_STREAM, () => sse([completeFrame(pipelineDraft({ instructions: 'nodes: [unclosed' }))])));
    const { onApplied } = renderDialog();
    ask('Anything');
    fireEvent.click(await screen.findByTestId('draft-apply'));
    expect(await screen.findByTestId('draft-apply-failed')).toBeInTheDocument();
    expect(usePipelineYamlStore.getState().yamlCode).toBe(SAVED_YAML);
    expect(onApplied).not.toHaveBeenCalled();
  });

  it('asks for the unsaved edits to be owned up to before it spends a model call', async () => {
    usePipelineYamlStore.setState({ yamlCode: SAVED_YAML.replace('type: llm', 'type: code') });
    const calls: number[] = [];
    server.use(
      http.post(BUILD_STREAM, () => {
        calls.push(1);
        return sse([completeFrame(pipelineDraft())]);
      }),
    );
    renderDialog();
    expect(screen.getByTestId('draft-unsaved-warning')).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText('Your request'), { target: { value: 'Anything' } });
    expect(screen.getByTestId('draft-generate')).toBeDisabled();
    fireEvent.click(screen.getByLabelText('Replace my unsaved changes if I apply the draft'));
    expect(screen.getByTestId('draft-generate')).toBeEnabled();
    fireEvent.click(screen.getByTestId('draft-generate'));
    await screen.findByTestId('draft-apply');
    expect(calls).toHaveLength(1);
  });

  it('says the limits of a click before it is made', () => {
    renderDialog();
    expect(screen.getByTestId('draft-limits')).toHaveTextContent('at most two tries');
    expect(screen.getByTestId('draft-limits')).toHaveTextContent('Nothing is saved until you save the pipeline');
    expect(screen.getByTestId('draft-limits')).toHaveTextContent('does not write HTTP or database nodes');
  });

  it('uses the one-shot route when the build has no stream', async () => {
    setBackendCapabilityForTests('aiDraftStreaming', false);
    server.use(http.post(BUILD_ONCE, () => HttpResponse.json(pipelineDraft())));
    renderDialog();
    ask('Anything');
    expect(await screen.findByTestId('draft-apply')).toBeEnabled();
  });

  it('keeps the request and names a draft the app cannot read', async () => {
    setBackendCapabilityForTests('aiDraftStreaming', false);
    server.use(http.post(BUILD_ONCE, () => HttpResponse.json({ instructions: 3 })));
    renderDialog();
    ask('Keep this text');
    expect(await screen.findByTestId('draft-failure')).toBeInTheDocument();
    expect(screen.getByDisplayValue('Keep this text')).toBeInTheDocument();
  });
});

describe('PipelineDraftDialog, refusals', () => {
  const cases: ReadonlyArray<[string, () => Response, string, RegExp]> = [
    ['402 budget', () => refusal(402, 'pipeline_draft_budget'), 'budget', /AI budget .* used up/],
    ['409 the base moved', () => refusal(409, 'pipeline_draft_base_moved', { current_revision: 'f'.repeat(64) }), 'moved', /Reload the page/],
    ['409 the version is published', () => refusal(409, 'pipeline_version_published'), 'published', /published and cannot be edited/],
    ['422 cut off', () => refusal(422, 'pipeline_draft_cut_off'), 'cutOff', /cut off/],
    ['422 not a pipeline', () => refusal(422, 'pipeline_draft_unparseable'), 'unparseable', /could not be read as a pipeline/],
    ['422 a credential', () => refusal(422, 'pipeline_draft_credentials'), 'credentials', /password, key or token/],
    ['422 the saved text cannot be patched', () => refusal(422, 'pipeline_draft_unpatchable'), 'unpatchable', /Edit it in the editor instead/],
    ['500 the rules could not be loaded', () => refusal(500, 'pipeline_schema_unavailable'), 'schemaUnavailable', /could not load the pipeline rules/],
    ['422 too many changes', () => refusal(422, 'pipeline_draft_too_many_changes'), 'tooMany', /more than 16 nodes/],
    ['502 the gateway', () => refusal(502, 'gateway_failed'), 'gateway', /did not answer/],
    ['503 no model backend', () => refusal(503, 'llm_gateway_not_configured'), 'unavailable', /not available on this deployment/],
    ['the stream ends early', () => sse([tokenFrame('{"no')]), 'streamCut', /connection closed/],
  ];
  it.each(cases)('%s has its own state and keeps the request', async (_name, answer, kind, text) => {
    server.use(http.post(BUILD_STREAM, answer));
    renderDialog();
    ask('Keep this text');
    const notice = await screen.findByTestId('draft-failure');
    expect(notice).toHaveAttribute('data-failure-kind', kind);
    expect(notice).toHaveTextContent(text);
    expect(screen.getByDisplayValue('Keep this text')).toBeInTheDocument();
    expect(screen.queryByTestId('draft-apply')).toBeNull();
  });

  it('lists the failed rules per node on a 422 from the stream', async () => {
    const issues = [
      { code: 'R_NODE_TYPE', node_id: 'fetch', message: 'Unknown node type' },
      { code: 'R_EDGE', node_id: 'end', message: 'No way out' },
    ];
    server.use(http.post(BUILD_STREAM, () => sse([errorFrame('pipeline_draft_invalid', 422, 'invalid', issues)])));
    renderDialog();
    ask('Anything');
    const list = await screen.findByTestId('draft-failure-issues');
    expect(list).toHaveTextContent('R_NODE_TYPE');
    expect(list).toHaveTextContent('Node fetch');
    expect(list).toHaveTextContent('Unknown node type');
    expect(list).toHaveTextContent('Node end');
    expect(screen.getByTestId('draft-failure')).toHaveAttribute('data-failure-kind', 'invalid');
  });

  it('lists the failed rules per node on a 422 before the stream opens', async () => {
    server.use(http.post(BUILD_STREAM, () => refusal(422, 'pipeline_draft_invalid', { issues: [{ code: 'R_X', node_id: 'n1', message: 'Broken' }] })));
    renderDialog();
    ask('Anything');
    expect(await screen.findByTestId('draft-failure-issues')).toHaveTextContent('Node n1');
  });
});

describe('PipelineDraftDialog, closing', () => {
  it('aborts the request when the dialog is closed during a stream, and drops a late answer', async () => {
    let aborted = false;
    let release: (() => void) | undefined;
    server.use(
      http.post(BUILD_STREAM, ({ request }) => {
        request.signal.addEventListener('abort', () => {
          aborted = true;
        });
        const encoder = new TextEncoder();
        const body = new ReadableStream({
          start(controller) {
            controller.enqueue(encoder.encode(tokenFrame('{"nodes"')));
            release = () => controller.close();
          },
        });
        return new HttpResponse(body, { headers: { 'Content-Type': 'text/event-stream' } });
      }),
    );
    const { onClose } = renderDialog();
    ask('Anything');
    expect(await screen.findByTestId('draft-progress')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId('draft-stream')).toHaveTextContent('{"nodes"'));

    fireEvent.click(screen.getByText('Cancel'));
    expect(onClose).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(aborted).toBe(true));
    release?.();
    expect(usePipelineYamlStore.getState().yamlCode).toBe(SAVED_YAML);
  });
});

describe('PipelineDraftDialog, Edit with AI', () => {
  it('sends the saved version, its revision and the selection, and shows the draft against the saved text', async () => {
    const bodies: Record<string, unknown>[] = [];
    server.use(
      http.post(EDIT_STREAM, async ({ request }) => {
        bodies.push((await request.json()) as Record<string, unknown>);
        return sse([completeFrame(pipelineDraft({ base_revision: 'x' }))]);
      }),
    );
    renderDialog({ mode: 'edit', edit: EDIT });
    await waitFor(() => expect(screen.getByLabelText('Your request')).toBeEnabled());
    fireEvent.change(screen.getByLabelText('Your request'), { target: { value: 'Make it a code node' } });
    await waitFor(() => expect(screen.getByTestId('draft-generate')).toBeEnabled());
    fireEvent.click(screen.getByTestId('draft-generate'));
    await screen.findByTestId('draft-yaml-diff');

    expect(bodies).toEqual([
      { user_description: 'Make it a code node', application_id: 'a1', version_id: 'v1', base_revision: await sha256Hex(SAVED_YAML) },
    ]);
    expect(bodies[0]).not.toHaveProperty('selected_node_ids');
    // The pipeline text itself is never sent: the server reads the saved version.
    expect(JSON.stringify(bodies[0])).not.toContain('entry_point');
  });

  it('tells a large pipeline with nothing selected how to select, and shows what the server refused with the same words', async () => {
    const big = `${SAVED_YAML}# ${'x'.repeat(50 * 1024)}\n`;
    server.use(http.post(EDIT_STREAM, () => refusal(422, 'pipeline_draft_out_of_scope', { issues: [{ code: 'R_SELECT_NODES', message: 'select nodes' }] })));
    renderDialog({ mode: 'edit', edit: { ...EDIT, savedInstructions: big } });
    expect(screen.getByTestId('draft-selection-needed')).toHaveTextContent('select the nodes on the canvas');
    await waitFor(() => expect(screen.getByLabelText('Your request')).toBeEnabled());
    fireEvent.change(screen.getByLabelText('Your request'), { target: { value: 'Change something' } });
    await waitFor(() => expect(screen.getByTestId('draft-generate')).toBeEnabled());
    fireEvent.click(screen.getByTestId('draft-generate'));
    const notice = await screen.findByTestId('draft-failure');
    expect(notice).toHaveAttribute('data-failure-kind', 'outOfScope');
    expect(notice).toHaveTextContent('hold Shift and click several');
  });

  it('sends the nodes selected on the canvas as the scope of the click, and says which the model will see', async () => {
    const bodies: Record<string, unknown>[] = [];
    server.use(
      http.post(EDIT_STREAM, async ({ request }) => {
        bodies.push((await request.json()) as Record<string, unknown>);
        return sse([completeFrame(pipelineDraft())]);
      }),
    );
    const big = `${SAVED_YAML}# ${'x'.repeat(50 * 1024)}\n`;
    const SELECTED = ['n1', 'n2'];
    function Canvas(): null {
      usePublishSelectedNodeIds(SELECTED);
      return null;
    }
    renderWithTheme(
      (
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <Canvas />
          <PipelineDraftDialog open onClose={vi.fn()} projectId="p1" mode="edit" edit={{ ...EDIT, savedInstructions: big }} />
        </QueryClientProvider>
      ) as ReactElement,
    );
    expect(await screen.findByTestId('draft-selection-used')).toHaveTextContent('n1, n2');
    await waitFor(() => expect(screen.getByLabelText('Your request')).toBeEnabled());
    fireEvent.change(screen.getByLabelText('Your request'), { target: { value: 'Change those' } });
    await waitFor(() => expect(screen.getByTestId('draft-generate')).toBeEnabled());
    fireEvent.click(screen.getByTestId('draft-generate'));
    await screen.findByTestId('draft-apply');
    expect(bodies[0]).toMatchObject({ selected_node_ids: ['n1', 'n2'] });
  });

  it('does not offer a small pipeline a selection hint', () => {
    renderDialog({ mode: 'edit', edit: EDIT });
    expect(screen.queryByTestId('draft-selection-needed')).toBeNull();
  });
});
