import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import type { ReactElement } from 'react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { SAVED_YAML } from '../test/pipelineDraftFixtures';
import { PipelineAiDraftButton, type PipelineAiDraftButtonProps } from './PipelineAiDraftButton';

/**
 * Who is offered Build with AI and Edit with AI: only a build that serves the
 * draft routes, and only a person who may make the change. A published (or
 * embedded) version is a release and shows no Edit with AI.
 */
const EDIT_VERSION = { id: 'v1', status: 'draft', instructions: SAVED_YAML };
const edit = (over: Partial<Extract<PipelineAiDraftButtonProps, { mode: 'edit' }>> = {}): PipelineAiDraftButtonProps => ({
  mode: 'edit',
  projectId: 'p1',
  canEdit: true,
  applicationId: 'a1',
  version: EDIT_VERSION,
  ...over,
});

function renderButton(props: PipelineAiDraftButtonProps): (next: PipelineAiDraftButtonProps) => void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const tree = (p: PipelineAiDraftButtonProps): ReactElement => (
    <QueryClientProvider client={queryClient}>
      <PipelineAiDraftButton {...p} />
    </QueryClientProvider>
  );
  const { rerender } = renderWithTheme(tree(props));
  return (next) => rerender(tree(next));
}

const allow = (...names: string[]): void => {
  server.use(getPermissionListMockHandler(names.map((name) => ({ name, enabled: true }))));
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  setBackendCapabilityForTests('aiGeneration', true);
});

afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

describe('PipelineAiDraftButton, Build with AI', () => {
  it('is shown to a person who may create a pipeline, and opens the dialog', async () => {
    allow(PERMISSIONS.pipelines.create);
    renderButton({ mode: 'build', projectId: 'p1' });
    fireEvent.click(await screen.findByTestId('pipeline-build-with-ai-button'));
    expect(screen.getByTestId('pipeline-draft-dialog')).toBeInTheDocument();
  });

  it('is not shown without the permission to create', async () => {
    allow('some.other.permission');
    renderButton({ mode: 'build', projectId: 'p1' });
    await waitFor(() => expect(screen.queryByTestId('pipeline-build-with-ai-button')).toBeNull());
  });

  it('is not shown while the build does not serve the draft routes', async () => {
    setBackendCapabilityForTests('aiGeneration', false);
    allow(PERMISSIONS.pipelines.create);
    renderButton({ mode: 'build', projectId: 'p1' });
    await waitFor(() => expect(screen.queryByTestId('pipeline-build-with-ai-button')).toBeNull());
  });
});

describe('PipelineAiDraftButton, Edit with AI', () => {
  it('is shown on a saved, editable version', () => {
    allow();
    renderButton(edit());
    expect(screen.getByTestId('pipeline-edit-with-ai-button')).toHaveTextContent('Edit with AI');
  });

  it.each(['published', 'embedded'])('is not shown on a %s version', (status) => {
    allow();
    renderButton(edit({ version: { ...EDIT_VERSION, status } }));
    expect(screen.queryByTestId('pipeline-edit-with-ai-button')).toBeNull();
  });

  it('is not shown to a person who may not edit, or before the pipeline is saved', () => {
    allow();
    renderButton(edit({ canEdit: false }));
    expect(screen.queryByTestId('pipeline-edit-with-ai-button')).toBeNull();
  });

  it('is not shown without a version', () => {
    allow();
    renderButton(edit({ version: undefined }));
    expect(screen.queryByTestId('pipeline-edit-with-ai-button')).toBeNull();
  });

  it('is not shown while the build does not serve the draft routes', () => {
    setBackendCapabilityForTests('aiGeneration', false);
    allow();
    renderButton(edit());
    expect(screen.queryByTestId('pipeline-edit-with-ai-button')).toBeNull();
  });
});

describe('PipelineAiDraftButton, a change of pipeline or version', () => {
  it.each([
    ['another version', { version: { ...EDIT_VERSION, id: 'v2' } }],
    ['another pipeline', { applicationId: 'a2' }],
  ])('closes the dialog for %s, and it does not come back on its own', async (_name, change) => {
    allow(PERMISSIONS.pipelines.create);
    const rerender = renderButton(edit());
    fireEvent.click(await screen.findByTestId('pipeline-edit-with-ai-button'));
    expect(screen.getByTestId('pipeline-draft-dialog')).toBeInTheDocument();
    rerender(edit(change));
    await waitFor(() => expect(screen.queryByTestId('pipeline-draft-dialog')).toBeNull());
    rerender(edit());
    expect(screen.queryByTestId('pipeline-draft-dialog')).toBeNull();
  });
});
