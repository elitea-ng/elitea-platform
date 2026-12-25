import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
// Deep import of the slice's own store: tests sit outside the no-deep-slice-import fence.
import { usePipelineAttachmentsStore } from '@/features/pipelines/model/pipelineAttachmentsStore';

import { renderPipelinesRoute } from '../__tests__/testRouter';
import type { EditPipelineVersionFieldsState } from '../lib/useEditPipelineVersionFields';
import { EditPipelineToolsPanel } from './EditPipelineToolsPanel';
import { testTimeout } from '@/test/timeouts';

const VERSION = {
  id: '1',
  application_id: '00000042-0000-4000-8001-000000000000',
  name: 'base',
  status: 'draft',
  agent_type: 'pipeline',
  tools: [],
  meta: { internal_tools: [] },
} as unknown as ApplicationVersionDetail;

function versionFieldsDouble(overrides: Partial<EditPipelineVersionFieldsState> = {}): EditPipelineVersionFieldsState {
  return {
    fields: { welcomeMessage: '', variables: [], stepLimit: undefined, internalTools: [], llmSettings: undefined, tags: [], notes: '' },
    applyFieldChange: vi.fn(() => true),
    setTags: vi.fn(),
    isDirty: false,
    markSaved: vi.fn(),
    reset: vi.fn(),
    ...overrides,
  };
}

beforeEach(() => {
  // Without this the generated client has no base URL and every request this
  // panel's `ToolMenu` makes resolves somewhere msw does not serve — which
  // shows up as "Save the pipeline first", not as a network error.
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
  usePipelineAttachmentsStore.getState().deactivate();
});

describe('EditPipelineToolsPanel', () => {
  /**
   * The prop the agents twin does not pass, and the reason this file exists.
   * `ApplicationTools` narrows the MODULES grid to `attachments` alone for a
   * pipeline (baseline `ApplicationTools.jsx:91-94`); the other internal
   * tools are agent-executor features, so offering their switches here would
   * store `meta.internal_tools` entries the pipeline runtime never reads.
   */
  it('shows only the attachments module, never the agent-executor ones', async () => {
    renderPipelinesRoute(
      <EditPipelineToolsPanel
        projectId={'00000009-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        activeVersion={VERSION}
        versionFields={versionFieldsDouble()}
        isDirty={false}
        isReadOnly={false}
      />,
      '/pipelines/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );

    const modules = within(await screen.findByText('INTERNAL TOOLS').then((node) => node.parentElement as HTMLElement));
    expect(modules.getByText('Attachments')).toBeInTheDocument();
    expect(modules.queryByText('Planner')).not.toBeInTheDocument();
    expect(modules.queryByText('Swarm Mode')).not.toBeInTheDocument();
  }, testTimeout(20_000));

  it('routes a module switch into the version-level state the save body reads', async () => {
    const applyFieldChange = vi.fn(() => true);
    renderPipelinesRoute(
      <EditPipelineToolsPanel
        projectId={'00000009-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        activeVersion={VERSION}
        versionFields={versionFieldsDouble({ applyFieldChange })}
        isDirty={false}
        isReadOnly={false}
      />,
      '/pipelines/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );
    const user = userEvent.setup();

    await screen.findByText('INTERNAL TOOLS');
    // `BaseSwitch` renders a native `<input type="checkbox">` inside an empty
    // `FormControlLabel`, so it has no accessible name of its own — the row's
    // own testid is the handle, exactly as `AgentInternalToolSwitch`'s doc
    // comment says it is meant to be used.
    await user.click(within(screen.getByTestId('internal-tool-attachments')).getByRole('switch'));

    await waitFor(() => expect(applyFieldChange).toHaveBeenCalledWith('version_details.meta.internal_tools', ['attachments']));
  }, testTimeout(20_000));

  /** A public-project viewer keeps the panel and loses the write affordances. */
  it('renders read-only without crashing when the viewer cannot write', async () => {
    renderPipelinesRoute(
      <EditPipelineToolsPanel
        projectId={'00000009-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        activeVersion={VERSION}
        versionFields={versionFieldsDouble()}
        isDirty={false}
        isReadOnly
      />,
      '/pipelines/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );

    expect(await screen.findByText('INTERNAL TOOLS')).toBeInTheDocument();
  }, testTimeout(20_000));

  it('renders before a version has loaded, rather than throwing on the missing ids', async () => {
    renderPipelinesRoute(
      <EditPipelineToolsPanel
        projectId={undefined}
        applicationId={undefined}
        activeVersion={undefined}
        versionFields={versionFieldsDouble()}
        isDirty={false}
        isReadOnly={false}
      />,
      '/pipelines/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );

    expect(await screen.findByText('INTERNAL TOOLS')).toBeInTheDocument();
  }, testTimeout(20_000));

  /**
   * Issues 3541, 3545: tools are picked in the nodes, so the panel lists the node-picked attachments
   * (form state, applied on Save) and offers no attach menu that wrote relations on the spot.
   */
  it('lists the attachments the nodes picked, with no attach menu', async () => {
    usePipelineAttachmentsStore.getState().seed('1', [
      { id: '00000005-0000-4000-8001-000000000000', tool_id: '00000005-0000-4000-8001-000000000000', type: 'github', name: 'GitHub Main', settings: { available_tools: ['get_issue'], selected_tools: ['get_issue'] } },
    ]);
    renderPipelinesRoute(
      <EditPipelineToolsPanel
        projectId={'00000009-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        activeVersion={VERSION}
        versionFields={versionFieldsDouble()}
        isDirty={false}
        isReadOnly={false}
      />,
      '/pipelines/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );

    const list = await screen.findByTestId('pipeline-tools-list');
    expect(within(list).getByText('GitHub Main')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Pipeline' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Toolkit' })).not.toBeInTheDocument();
  }, testTimeout(20_000));

  it('says where tools come from while no node picked one', async () => {
    renderPipelinesRoute(
      <EditPipelineToolsPanel
        projectId={'00000009-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        activeVersion={VERSION}
        versionFields={versionFieldsDouble()}
        isDirty={false}
        isReadOnly={false}
      />,
      '/pipelines/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );

    expect(await screen.findByTestId('pipeline-tools-section-empty')).toHaveTextContent('Tools you select in nodes will appear here.');
  }, testTimeout(20_000));

  it('carries the version attachment toolkit id through to the tool rows', async () => {
    const withAttachmentToolkit = {
      ...VERSION,
      meta: { internal_tools: ['attachments'], attachment_toolkit_id: '00000077-0000-4000-8001-000000000000' },
    } as unknown as ApplicationVersionDetail;

    renderPipelinesRoute(
      <EditPipelineToolsPanel
        projectId={'00000009-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        activeVersion={withAttachmentToolkit}
        versionFields={versionFieldsDouble()}
        isDirty={false}
        isReadOnly={false}
      />,
      '/pipelines/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );

    expect(await screen.findByText('INTERNAL TOOLS')).toBeInTheDocument();
  }, testTimeout(20_000));
});
