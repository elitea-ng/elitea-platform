import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithRouterAndProject } from '../../__tests__/testUtils';
import type { PickerToolEntry } from '../../lib/tool-picker/toolPicker.types';
import { usePipelineAttachmentsStore } from '../../model/pipelineAttachmentsStore';
import { usePipelineYamlStore } from '../../model/pipelineYamlStore';
import { PipelineAttachmentsList } from './PipelineAttachmentsList';
import { PipelineToolsSection } from './PipelineToolsSection';
import { ProjectToolkitPicker } from './ProjectToolkitPicker';
import { ProjectToolkitsMultiPicker } from './ProjectToolkitsMultiPicker';

/*
 * Issue 3998 (the pipeline half of issue 3982): the pipeline toolkit pickers read the
 * toolkit TYPE catalogue's `unavailable` verdict. A toolkit whose type the agent worker
 * cannot run is listed disabled with the server's reason and cannot be bound to a node;
 * one already attached stays listed, with a banner. Both reads are answered at the
 * network boundary, as the server serves them.
 */

const BASE = '/api/v2';
const PROJECT_ID = 'proj-1';
const REASON = "Agents, chats and pipelines can't use this toolkit yet: this deployment's agent worker does not run toolkits from the wikis provider.";

const CATALOGUE: Readonly<Record<string, unknown>> = {
  wikis_query: { metadata: { hidden: true, unavailable: true, unavailable_reason: REASON } },
  github: { metadata: { label: 'GitHub' } },
};

const ROWS = [
  { id: '00000001-0000-4000-8001-000000000000', type: 'wikis_query', name: 'Docs wiki', toolkit_name: 'docs_wiki' },
  { id: '00000002-0000-4000-8001-000000000000', type: 'github', name: 'Repo', toolkit_name: 'repo' },
];

function serve(catalogue: Readonly<Record<string, unknown>> | null): void {
  server.use(
    http.get(`${BASE}/elitea_core/toolkits/prompt_lib/${PROJECT_ID}`, () =>
      catalogue === null ? HttpResponse.json({ error: 'down' }, { status: 500 }) : HttpResponse.json(catalogue),
    ),
    http.get(`${BASE}/elitea_core/tools/prompt_lib/${PROJECT_ID}`, ({ request }) =>
      HttpResponse.json(new URL(request.url).searchParams.get('mcp') === 'true' ? { total: 0, rows: [] } : { total: ROWS.length, rows: ROWS }),
    ),
    http.get(`${BASE}/elitea_core/platform_settings/prompt_lib`, () => HttpResponse.json({ mcp_enabled: false })),
  );
}

function option(options: readonly HTMLElement[], text: string): HTMLElement | undefined {
  return options.find((element) => element.textContent?.includes(text));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  usePipelineAttachmentsStore.getState().deactivate();
  resetGeneratedClient();
});

describe('pipeline toolkit pickers — toolkit types the agent worker cannot run (issue 3998)', () => {
  it('lists an unavailable toolkit disabled with the reason and does not bind it', async () => {
    serve(CATALOGUE);
    const user = userEvent.setup();
    const onSelect = vi.fn();
    const view = renderWithRouterAndProject(
      <ProjectToolkitPicker onSelect={onSelect} pickerContext={{ projectId: PROJECT_ID }} data-testid="tk-picker" />,
      PROJECT_ID,
    );

    await user.click(await view.findByTestId('tk-picker'));
    await view.findByText('Repo');
    await vi.waitFor(() => expect(option(view.getAllByTestId('tk-picker-option'), 'Docs wiki')).toHaveAttribute('aria-disabled', 'true'));
    expect(view.getByLabelText(REASON)).toBeInTheDocument();
    expect(option(view.getAllByTestId('tk-picker-option'), 'Repo')).not.toHaveAttribute('aria-disabled', 'true');

    await user.click(view.getByText('Repo'));
    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: '00000002-0000-4000-8001-000000000000' }), 'repo');
  });

  it('binds it once the catalogue stops marking it (the worker learned the type)', async () => {
    serve({ ...CATALOGUE, wikis_query: { metadata: { label: 'wikis_query' } } });
    const user = userEvent.setup();
    const onSelect = vi.fn();
    const view = renderWithRouterAndProject(
      <ProjectToolkitPicker onSelect={onSelect} pickerContext={{ projectId: PROJECT_ID }} data-testid="tk-picker" />,
      PROJECT_ID,
    );

    await user.click(await view.findByTestId('tk-picker'));
    await user.click(await view.findByText('Docs wiki'));
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: '00000001-0000-4000-8001-000000000000' }), 'docs_wiki');
  });

  it('does not offer a row before the catalogue has answered', async () => {
    serve(CATALOGUE);
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    server.use(
      http.get(`${BASE}/elitea_core/toolkits/prompt_lib/${PROJECT_ID}`, async () => {
        await gate;
        return HttpResponse.json(CATALOGUE);
      }),
    );
    const user = userEvent.setup();
    const onSelect = vi.fn();
    const view = renderWithRouterAndProject(
      <ProjectToolkitPicker onSelect={onSelect} pickerContext={{ projectId: PROJECT_ID }} data-testid="tk-picker" />,
      PROJECT_ID,
    );

    await user.click(await view.findByTestId('tk-picker'));
    await view.findByText('Repo');
    expect(option(view.getAllByTestId('tk-picker-option'), 'Docs wiki')).toHaveAttribute('aria-disabled', 'true');
    expect(option(view.getAllByTestId('tk-picker-option'), 'Repo')).toHaveAttribute('aria-disabled', 'true');
    expect(onSelect).not.toHaveBeenCalled();

    release();
    await vi.waitFor(() => expect(option(view.getAllByTestId('tk-picker-option'), 'Repo')).not.toHaveAttribute('aria-disabled', 'true'));
    expect(option(view.getAllByTestId('tk-picker-option'), 'Docs wiki')).toHaveAttribute('aria-disabled', 'true');
  });

  it('does not read a catalogue that failed to load as "unavailable"', async () => {
    serve(null);
    const user = userEvent.setup();
    const view = renderWithRouterAndProject(
      <ProjectToolkitPicker onSelect={vi.fn()} pickerContext={{ projectId: PROJECT_ID }} data-testid="tk-picker" />,
      PROJECT_ID,
    );

    await user.click(await view.findByTestId('tk-picker'));
    await view.findByText('Docs wiki');
    expect(option(view.getAllByTestId('tk-picker-option'), 'Docs wiki')).not.toHaveAttribute('aria-disabled', 'true');
  });

  it('LLM node multi-picker: refuses an unpicked one, keeps a picked one removable', async () => {
    serve(CATALOGUE);
    const user = userEvent.setup();
    const onAdd = vi.fn();
    const onRemove = vi.fn();
    const attached: PickerToolEntry = { id: '00000003-0000-4000-8001-000000000000', type: 'wikis_query', name: 'Old wiki', toolkit_name: 'old_wiki' };
    const view = renderWithRouterAndProject(
      <ProjectToolkitsMultiPicker
        value={['old_wiki']}
        onAdd={onAdd}
        onRemove={onRemove}
        pickerContext={{ projectId: PROJECT_ID, attachedTools: [attached], yamlJsonObject: { nodes: [{ id: 'llm', toolkit_name: 'old_wiki' }] } }}
        data-testid="multi-picker"
      />,
      PROJECT_ID,
    );

    await user.click(await view.findByTestId('multi-picker'));
    await view.findByText('Repo');
    await vi.waitFor(() => expect(option(view.getAllByTestId('multi-picker-option'), 'Docs wiki')).toHaveAttribute('aria-disabled', 'true'));
    expect(onAdd).not.toHaveBeenCalled();

    const picked = option(view.getAllByTestId('multi-picker-option'), 'Old wiki');
    expect(picked).not.toHaveAttribute('aria-disabled', 'true');
    // Still selectable, but not silent: the reason shows under its name.
    expect(view.getByTestId('multi-picker-option-notice')).toHaveTextContent(REASON);
    await user.click(picked as HTMLElement);
    expect(onRemove).toHaveBeenCalledWith('old_wiki');
  });
});

describe('pipeline attachments — an attached toolkit the agent worker cannot run (issue 3998)', () => {
  const unavailable: PickerToolEntry = { id: '00000001-0000-4000-8001-000000000000', type: 'wikis_query', name: 'Docs wiki', toolkit_name: 'docs_wiki' };
  const available: PickerToolEntry = { id: '00000002-0000-4000-8001-000000000000', type: 'github', name: 'Repo', toolkit_name: 'repo' };
  const yaml = { nodes: [{ id: 'n1', type: 'toolkit', toolkit_name: 'docs_wiki' }, { id: 'n2', type: 'toolkit', toolkit_name: 'repo' }] };

  it('keeps the attachment listed with a banner carrying the reason (Tools list)', async () => {
    serve(CATALOGUE);
    usePipelineAttachmentsStore.getState().seed('v1', [unavailable, available]);
    usePipelineYamlStore.setState({ yamlJsonObject: yaml, initYamlJsonObject: yaml });
    const view = renderWithRouterAndProject(
      <PipelineAttachmentsList projectId={PROJECT_ID} versionStatus="draft" attachmentToolkitId={undefined} disabled={false} />,
      PROJECT_ID,
    );

    expect(await view.findByText(REASON)).toBeInTheDocument();
    expect(view.getAllByTestId('pipeline-tool-card')).toHaveLength(2);
    expect(view.getAllByText(REASON)).toHaveLength(1);
  });

  it('shows the same banner in the read-only Tools section, and none once the type is available', async () => {
    serve(CATALOGUE);
    const view = renderWithRouterAndProject(
      <PipelineToolsSection tools={[unavailable, available]} yamlJsonObject={yaml} entityProjectId={PROJECT_ID} />,
      PROJECT_ID,
    );
    expect(await view.findByText(REASON)).toBeInTheDocument();
    view.unmount();

    // The verdict is per type: wikis_query joined the worker, github left it.
    const other = 'This toolkit is not available on this deployment.';
    serve({ wikis_query: { metadata: { label: 'wikis_query' } }, github: { metadata: { unavailable: true } } });
    const after = renderWithRouterAndProject(
      <PipelineToolsSection tools={[unavailable, available]} yamlJsonObject={yaml} entityProjectId={PROJECT_ID} />,
      PROJECT_ID,
    );
    expect(await after.findByText(other)).toBeInTheDocument();
    expect(after.getAllByText(other)).toHaveLength(1);
    expect(after.queryByText(REASON)).not.toBeInTheDocument();
  });
});
