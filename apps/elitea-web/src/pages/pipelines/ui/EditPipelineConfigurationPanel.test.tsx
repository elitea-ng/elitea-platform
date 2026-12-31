import { fireEvent, screen, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';

import { renderPipelinesRoute } from '../__tests__/testRouter';
import { EditPipelineConfigurationPanel } from './EditPipelineConfigurationPanel';

const globals = globalThis as unknown as Record<string, unknown>;

beforeEach(() => {
  globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public-1' };
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/configurations/models/:projectId', () =>
      HttpResponse.json({
        items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: '00000009-0000-4000-8001-000000000000', default: true }],
        default_model_name: 'gpt-4o',
      }),
    ),
    http.get('*/elitea_core/tags/prompt_lib/:projectId', () => HttpResponse.json({ rows: [] })),
    http.get('*/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ rows: [] })),
    http.get('*/elitea_core/applications/prompt_lib/:projectId', () => HttpResponse.json({ rows: [] })),
    http.get('*/elitea_core/pipeline_trigger/prompt_lib/:projectId/:versionId', () => HttpResponse.json({ rows: [] })),
    http.get('*/elitea_core/schedule/prompt_lib/:projectId/:versionId', () => HttpResponse.json({ rows: [] })),
    http.get('*/elitea_core/schedules/prompt_lib/:projectId', () => HttpResponse.json({ rows: [] })),
  );
});

afterEach(() => {
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
});

interface NotesHarness {
  readonly applyFieldChange: ReturnType<typeof vi.fn>;
}

function renderNotesPanel(status: string, versionExtras: Record<string, unknown> = {}): NotesHarness {
  const applyFieldChange = vi.fn(() => true);
  renderPipelinesRoute(
    <EditPipelineConfigurationPanel
      projectId={'00000009-0000-4000-8001-000000000000'}
      applicationId={'00000042-0000-4000-8001-000000000000'}
      activeVersion={{ id: '00000007-0000-4000-8001-000000000000', name: 'base', status, instructions: 'nodes: []', meta: { notes: 'stored note' }, ...versionExtras } as never}
      editor={{
        values: {
          name: 'Notes Pipeline',
          description: '',
          version_details: { id: '00000007-0000-4000-8001-000000000000', welcome_message: '', conversation_starters: [], variables: [], meta: {} },
        } as never,
        onFieldChange: vi.fn(),
      }}
      versionFields={{
        fields: { tags: [], tools: [], internalTools: [], llmSettings: undefined, notes: 'stored note' },
        setTags: vi.fn(),
        applyFieldChange,
        reset: vi.fn(),
      } as never}
      isEditorDisabled={false}
      isDirty={false}
      isReadOnly={false}
      onModelSettingsChange={vi.fn()}
    />,
    '/pipelines/all/00000042-0000-4000-8001-000000000000',
    { projectId: '00000009-0000-4000-8001-000000000000' },
  );
  return { applyFieldChange };
}

async function notesBox(): Promise<HTMLElement> {
  const panel = await screen.findByTestId('edit-pipeline-configuration-panel');
  return within(panel).getByDisplayValue('stored note');
}

describe('EditPipelineConfigurationPanel', () => {
  // Issue 3547 — the Editor notes section, after Advanced and before Information.
  it('renders Editor notes after Advanced and routes an edit into the version fields', async () => {
    const { applyFieldChange } = renderNotesPanel('draft');
    const box = await notesBox();
    const text = (await screen.findByTestId('edit-pipeline-configuration-panel')).textContent ?? '';
    expect(text.indexOf('EDITOR NOTES')).toBeGreaterThan(text.indexOf('Advanced'));
    expect(text.indexOf('EDITOR NOTES')).toBeLessThan(text.indexOf('Information'));

    fireEvent.change(box, { target: { value: 'new note' } });
    expect(applyFieldChange).toHaveBeenCalledWith('version_details.notes', 'new note');
  });

  it('keeps the note read-only on a published version', async () => {
    renderNotesPanel('published');
    expect(await notesBox()).toBeDisabled();
  });

  it('orders left config accordions as General -> Tools -> Welcome -> Starters -> Triggers & schedules -> Advanced -> Information and preserves MCP access toggle', async () => {
    renderPipelinesRoute(
      <EditPipelineConfigurationPanel
        projectId={'00000009-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        activeVersion={{ id: '00000007-0000-4000-8001-000000000000', name: 'base', status: 'draft', instructions: 'nodes: []' } as never}
        editor={{
          values: {
            name: 'Order Pipeline',
            description: 'Checks section order',
            version_details: {
              id: '00000007-0000-4000-8001-000000000000',
              welcome_message: '',
              conversation_starters: [],
              variables: [],
              meta: {},
            },
          } as never,
          onFieldChange: vi.fn(),
        }}
        versionFields={{
          fields: {
            tags: [{ id: '00000001-0000-4000-8001-000000000000', name: 'mcp', data: null }],
            tools: [],
            internalTools: [],
            llmSettings: { model_name: 'gpt-4o', model_project_id: '00000009-0000-4000-8001-000000000000' },
          },
          setTags: vi.fn(),
          setTools: vi.fn(),
          setInternalTools: vi.fn(),
          applyFieldChange: vi.fn(),
          reset: vi.fn(),
        } as never}
        isEditorDisabled={false}
        isDirty={false}
        isReadOnly={false}
        onModelSettingsChange={vi.fn()}
      />,
      '/pipelines/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );

    const panel = await screen.findByTestId('edit-pipeline-configuration-panel');
    const text = panel.textContent ?? '';
    const positions = [
      text.indexOf('General'),
      text.indexOf('Tools'),
      text.indexOf('Welcome'),
      text.indexOf('Starters') >= 0 ? text.indexOf('Starters') : text.indexOf('starters'),
      text.indexOf('Triggers & schedules'),
      text.indexOf('Advanced'),
      text.indexOf('Information'),
    ];
    for (const pos of positions) {
      expect(pos).toBeGreaterThanOrEqual(0);
    }
    for (let i = 1; i < positions.length; i += 1) {
      expect(positions[i]).toBeGreaterThan(positions[i - 1] as number);
    }
    expect(screen.getByText(/Enable MCP access/i)).toBeInTheDocument();
  });

  // ADR-0080 (#5029): the Auto-discovery switch sits under the description and shows what the version stores.
  it('shows the Auto-discovery switch off for a version that is switched out, and read-only once published', async () => {
    renderNotesPanel('published', { discovery_off: true });
    const panel = await screen.findByTestId('edit-pipeline-configuration-panel');
    const toggle = await within(panel).findByRole('switch', { name: 'Auto-discovery' });
    expect(toggle).not.toBeChecked();
    expect(toggle).toBeDisabled();
    expect(within(panel).getByTestId('item-discovery-published')).toBeInTheDocument();
  });

  it('shows the Auto-discovery switch on for a draft that stores no value, and ready to change', async () => {
    renderNotesPanel('draft');
    const panel = await screen.findByTestId('edit-pipeline-configuration-panel');
    const toggle = await within(panel).findByRole('switch', { name: 'Auto-discovery' });
    expect(toggle).toBeChecked();
    expect(toggle).toBeEnabled();
  });
});
