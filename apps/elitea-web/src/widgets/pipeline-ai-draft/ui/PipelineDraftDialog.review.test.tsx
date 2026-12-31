import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { http } from 'msw';
import type { ReactElement } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { usePipelineYamlStore } from '@/features/pipelines/model/pipelineYamlStore';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetBackendCapabilitiesForTests } from '@/shared/config/backendCapabilities';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { EDIT, EDIT_STREAM, refusal, renderDialog } from '../test/dialogHarness';
import { DRAFT_YAML, SAVED_YAML, pipelineDraft } from '../test/pipelineDraftFixtures';
import { completeFrame, sse } from '../test/pipelineDraftStream';
import { PipelineDraftDialog, type PipelineDraftDialogProps } from './PipelineDraftDialog';

/**
 * The review's safeguards: what a run is pinned to, what a person who cannot
 * see or cannot use a mouse is told, and the texts of two refusals that used
 * to say the wrong thing.
 */
beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  usePipelineYamlStore.setState({ yamlCode: SAVED_YAML, initYamlCode: SAVED_YAML, yamlJsonObject: {}, resetFlag: false });
});

afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

const answerWith = (draft = pipelineDraft()): void => server.use(http.post(EDIT_STREAM, () => sse([completeFrame(draft)])));

function renderEdit(props: Partial<PipelineDraftDialogProps>): (next: Partial<PipelineDraftDialogProps>) => void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const tree = (p: Partial<PipelineDraftDialogProps>): ReactElement => (
    <QueryClientProvider client={queryClient}>
      <PipelineDraftDialog open onClose={vi.fn()} projectId="p1" mode="edit" edit={EDIT} {...p} />
    </QueryClientProvider>
  );
  const { rerender } = renderWithTheme(tree(props));
  return (next) => rerender(tree(next));
}

const askWhenReady = async (text: string): Promise<void> => {
  await waitFor(() => expect(screen.getByLabelText('Your request')).toBeEnabled());
  fireEvent.change(screen.getByLabelText('Your request'), { target: { value: text } });
  await waitFor(() => expect(screen.getByTestId('draft-generate')).toBeEnabled());
  fireEvent.click(screen.getByTestId('draft-generate'));
};

describe('a run is pinned to the version it was made for', () => {
  it.each([
    ['another version', { edit: { ...EDIT, versionId: 'v2' } }],
    ['another pipeline', { edit: { ...EDIT, applicationId: 'a2' } }],
    ['a changed saved text', { edit: { ...EDIT, savedInstructions: `${SAVED_YAML}# changed\n` } }],
  ])('refuses Apply when the live version is %s, and writes nothing to the editor', async (_name, change) => {
    answerWith();
    const rerender = renderEdit({});
    await askWhenReady('Make it code');
    await screen.findByTestId('draft-apply');
    expect(screen.queryByTestId('draft-stale')).toBeNull();
    expect(screen.getByTestId('draft-apply')).toBeEnabled();

    rerender(change);
    expect(await screen.findByTestId('draft-stale')).toBeInTheDocument();
    expect(screen.getByTestId('draft-apply')).toBeDisabled();
    fireEvent.click(screen.getByTestId('draft-apply'));
    expect(usePipelineYamlStore.getState().yamlCode).toBe(SAVED_YAML);
  });

  it('shows the diff against the text the run was made for, not against the live text', async () => {
    answerWith();
    const rerender = renderEdit({});
    await askWhenReady('Make it code');
    await screen.findByTestId('draft-apply');
    rerender({ edit: { ...EDIT, savedInstructions: 'state: {}\nnodes: []\n' } });
    const diff = await screen.findByTestId('draft-yaml-diff');
    expect(diff).toHaveTextContent('type: llm');
    expect(diff).not.toHaveTextContent('nodes: []');
  });
});

describe('the unsaved edits Apply would drop', () => {
  it('are noticed when only a comment was added, because Apply would drop it too', () => {
    usePipelineYamlStore.setState({ yamlCode: `${SAVED_YAML}# my note\n` });
    renderDialog({ mode: 'edit', edit: EDIT });
    expect(screen.getByTestId('draft-unsaved-warning')).toBeInTheDocument();
    expect(screen.getByTestId('draft-generate')).toBeDisabled();
  });
});

describe('the request field', () => {
  it('does not submit on the Enter that confirms an IME composition, and submits on a plain Enter', async () => {
    const requests: string[] = [];
    server.use(
      http.post(EDIT_STREAM, () => {
        requests.push('sent');
        return sse([completeFrame(pipelineDraft())]);
      }),
    );
    renderEdit({});
    await waitFor(() => expect(screen.getByLabelText('Your request')).toBeEnabled());
    const field = screen.getByLabelText('Your request');
    fireEvent.change(field, { target: { value: 'へんしゅう' } });
    fireEvent.keyDown(field, { key: 'Enter', isComposing: true });
    fireEvent.keyDown(field, { key: 'Process' });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(requests).toHaveLength(0);
    fireEvent.keyDown(field, { key: 'Enter' });
    await screen.findByTestId('draft-apply');
    expect(requests).toHaveLength(1);
  });
});

describe('what a screen reader and a keyboard user get', () => {
  it('moves focus to the review heading when the draft arrives', async () => {
    answerWith();
    renderEdit({});
    await askWhenReady('Make it code');
    const heading = await screen.findByTestId('draft-review-heading');
    // The heading takes the focus in an effect, which may run after `findBy` has already returned.
    await waitFor(() => expect(heading).toHaveFocus());
  });

  it('announces the progress and the result in a status region that is there from the start', async () => {
    let release: () => void = () => undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    server.use(
      http.post(EDIT_STREAM, async () => {
        await gate;
        return sse([completeFrame(pipelineDraft())]);
      }),
    );
    renderEdit({});
    const status = screen.getByRole('status');
    expect(status).toHaveTextContent('');
    await askWhenReady('Make it code');
    await waitFor(() => expect(status).toHaveTextContent('Drafting your pipeline. Please wait.'));
    release();
    await waitFor(() => expect(status).toHaveTextContent('The draft is ready. Review it before you apply it.'));
    expect(screen.getByRole('status')).toBe(status);
  });
});

describe('refusals that said the wrong thing', () => {
  it('says the saved pipeline is not valid and that no model was called (R_BASE_UNREADABLE)', async () => {
    server.use(http.post(EDIT_STREAM, () => refusal(422, 'pipeline_draft_invalid', { issues: [{ code: 'R_BASE_UNREADABLE', message: 'the saved pipeline is not valid YAML' }] })));
    renderEdit({});
    await askWhenReady('Make it code');
    const notice = await screen.findByTestId('draft-failure');
    expect(notice).toHaveAttribute('data-failure-kind', 'baseUnreadable');
    expect(notice).toHaveTextContent('The saved pipeline is not valid');
    expect(notice).toHaveTextContent('No model was called');
    expect(notice).not.toHaveTextContent('The model did not make a valid pipeline');
  });

  it('tells the person to select fewer nodes, at most 128, when the selection is too large (R_SELECT_FEWER)', async () => {
    server.use(http.post(EDIT_STREAM, () => refusal(422, 'pipeline_draft_out_of_scope', { issues: [{ code: 'R_SELECT_FEWER', field: 'selected_node_ids', message: 'over' }] })));
    renderEdit({});
    await askWhenReady('Make it code');
    const notice = await screen.findByTestId('draft-failure');
    expect(notice).toHaveAttribute('data-failure-kind', 'selectFewer');
    expect(notice).toHaveTextContent('select fewer nodes (at most 128)');
  });

  it('keeps asking for a selection when no node was selected (R_SELECT_NODES)', async () => {
    server.use(http.post(EDIT_STREAM, () => refusal(422, 'pipeline_draft_out_of_scope', { issues: [{ code: 'R_SELECT_NODES', message: 'select nodes' }] })));
    renderEdit({});
    await askWhenReady('Make it code');
    expect(await screen.findByTestId('draft-failure')).toHaveAttribute('data-failure-kind', 'outOfScope');
  });
});

describe('the review of a draft with characters that cannot be seen', () => {
  it('flags the draft, writes the characters out in the diff, and fixes the direction', async () => {
    const hidden = DRAFT_YAML.replace('print(1)', 'print(1)\u200B\u202E');
    answerWith(pipelineDraft({ instructions: hidden }));
    renderEdit({});
    await askWhenReady('Make it code');
    expect(await screen.findByTestId('draft-invisible-warning')).toBeInTheDocument();
    const diff = screen.getByTestId('draft-yaml-diff');
    expect(diff).toHaveTextContent('print(1)⟦U+200B⟧⟦U+202E⟧');
    expect(diff.closest('[dir="ltr"]')).not.toBeNull();
  });
});
