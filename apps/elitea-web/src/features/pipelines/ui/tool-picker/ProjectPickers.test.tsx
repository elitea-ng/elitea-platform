import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithRouterAndProject } from '../../__tests__/testUtils';
import { AgentVersionSelect } from './AgentVersionSelect';
import { ProjectAgentPicker } from './ProjectAgentPicker';
import { ProjectToolkitPicker } from './ProjectToolkitPicker';
import { ProjectToolkitsMultiPicker } from './ProjectToolkitsMultiPicker';

const BASE = '/api/v2';
const PROJECT_ID = 'proj-1';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/toolkits/prompt_lib/${PROJECT_ID}`, () => HttpResponse.json({})),
    http.get(`${BASE}/elitea_core/platform_settings/prompt_lib`, () =>
      HttpResponse.json({ mcp_enabled: true, mcp_in_menu_enabled: true }),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Project pickers and AgentVersionSelect', () => {
  it('ProjectAgentPicker loads grouped agents & pipelines and disables Swarm agents (EL-7085)', async () => {
    const user = userEvent.setup();
    const onSelect = vi.fn();

    server.use(
      http.get(`${BASE}/elitea_core/applications/prompt_lib/${PROJECT_ID}`, ({ request }) => {
        const url = new URL(request.url);
        const type = url.searchParams.get('agents_type');
        if (type === 'pipeline') {
          return HttpResponse.json({
            total: 1,
            rows: [{ id: '00000020-0000-4000-8001-000000000000', name: 'DeployPipe', agent_type: 'pipeline' }],
          });
        }
        return HttpResponse.json({
          total: 2,
          rows: [
            { id: '00000010-0000-4000-8001-000000000000', name: 'HelperAgent', agent_type: 'classic' },
            { id: '00000011-0000-4000-8001-000000000000', name: 'SwarmAgent', agent_type: 'classic', has_swarm: true },
          ],
        });
      }),
    );

    const { findByTestId, findByText, getAllByTestId } = renderWithRouterAndProject(
      <ProjectAgentPicker
        onSelect={onSelect}
        pickerContext={{ projectId: PROJECT_ID }}
        data-testid="agent-picker"
      />,
      PROJECT_ID,
    );

    await user.click(await findByTestId('agent-picker'));
    expect(await findByText('HelperAgent')).toBeInTheDocument();
    expect(await findByText('DeployPipe')).toBeInTheDocument();

    const options = getAllByTestId('agent-picker-option');
    const swarmOption = options.find((el) => el.textContent?.includes('SwarmAgent'));
    expect(swarmOption).toHaveAttribute('aria-disabled', 'true');

    await user.click(await findByText('HelperAgent'));
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ name: 'HelperAgent' }));
  });

  it('ProjectAgentPicker asks for nesting tiers and disables a row a pipeline cannot nest (issue 3542)', async () => {
    const user = userEvent.setup();
    const asked: (string | null)[] = [];
    server.use(
      http.get(`${BASE}/elitea_core/applications/prompt_lib/${PROJECT_ID}`, ({ request }) => {
        const url = new URL(request.url);
        asked.push(url.searchParams.get('include_nesting_tiers'));
        if (url.searchParams.get('agents_type') === 'pipeline') return HttpResponse.json({ total: 0, rows: [] });
        return HttpResponse.json({
          total: 2,
          rows: [
            { id: '00000030-0000-4000-8001-000000000000', name: 'SixTiers', agent_type: 'classic', agent_subtree_tiers: 6, max_agent_nesting_tiers: 6 },
            { id: '00000031-0000-4000-8001-000000000000', name: 'FiveTiers', agent_type: 'classic', agent_subtree_tiers: 5, max_agent_nesting_tiers: 6 },
          ],
        });
      }),
    );

    const { findByTestId, findByText, getAllByTestId } = renderWithRouterAndProject(
      <ProjectAgentPicker onSelect={vi.fn()} pickerContext={{ projectId: PROJECT_ID }} data-testid="agent-picker" />,
      PROJECT_ID,
    );

    await user.click(await findByTestId('agent-picker'));
    expect(await findByText('FiveTiers')).toBeInTheDocument();
    expect(asked.length).toBeGreaterThan(0);
    expect(asked.every((value) => value === 'true')).toBe(true);
    const options = getAllByTestId('agent-picker-option');
    // The pipeline root is tier 1: 1 + 6 > 6 is refused by Main, 1 + 5 fits.
    expect(options.find((el) => el.textContent?.includes('SixTiers'))).toHaveAttribute('aria-disabled', 'true');
    expect(options.find((el) => el.textContent?.includes('FiveTiers'))).not.toHaveAttribute('aria-disabled', 'true');
  });

  it('ProjectToolkitPicker loads project toolkits and selects an item', async () => {
    const user = userEvent.setup();
    const onSelect = vi.fn();

    server.use(
      http.get(`${BASE}/elitea_core/tools/prompt_lib/${PROJECT_ID}`, () =>
        HttpResponse.json({
          total: 1,
          rows: [{ id: '00000005-0000-4000-8001-000000000000', type: 'github', name: 'GitHub Main', toolkit_name: 'gh_main' }],
        }),
      ),
    );

    const { findByTestId, findByText } = renderWithRouterAndProject(
      <ProjectToolkitPicker
        onSelect={onSelect}
        pickerContext={{ projectId: PROJECT_ID }}
        data-testid="tk-picker"
      />,
      PROJECT_ID,
    );

    await user.click(await findByTestId('tk-picker'));
    await user.click(await findByText('GitHub Main'));
    expect(onSelect).toHaveBeenCalledWith(
      expect.objectContaining({ id: '00000005-0000-4000-8001-000000000000', name: 'GitHub Main' }),
      'gh_main',
    );
  });

  it('ProjectToolkitsMultiPicker toggles toolkits and MCPs while keeping menu open', async () => {
    const user = userEvent.setup();
    const onAdd = vi.fn();
    const onRemove = vi.fn();

    server.use(
      http.get(`${BASE}/elitea_core/tools/prompt_lib/${PROJECT_ID}`, ({ request }) => {
        const url = new URL(request.url);
        const isMcp = url.searchParams.get('mcp') === 'true';
        return HttpResponse.json({
          total: 1,
          rows: isMcp
            ? [{ id: '00000008-0000-4000-8001-000000000000', type: 'mcp', name: 'DocsMCP', toolkit_name: 'docs_mcp', meta: { mcp: true } }]
            : [{ id: '00000005-0000-4000-8001-000000000000', type: 'github', name: 'GitHub', toolkit_name: 'gh' }],
        });
      }),
    );

    const { findByTestId, findByText } = renderWithRouterAndProject(
      <ProjectToolkitsMultiPicker
        value={['gh']}
        onAdd={onAdd}
        onRemove={onRemove}
        pickerContext={{ projectId: PROJECT_ID }}
        data-testid="multi-picker"
      />,
      PROJECT_ID,
    );

    await user.click(await findByTestId('multi-picker'));
    await user.click(await findByText('DocsMCP'));
    expect(onAdd).toHaveBeenCalledWith(expect.objectContaining({ id: '00000008-0000-4000-8001-000000000000' }), 'docs_mcp', true);

    await user.click(await findByText('GitHub'));
    expect(onRemove).toHaveBeenCalledWith('gh');
  });

  it('AgentVersionSelect loads versions and reports missing version error', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/application/prompt_lib/${PROJECT_ID}/00000042-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({
          id: '00000042-0000-4000-8001-000000000000',
          name: 'Bot',
          versions: [
            { id: '00000001-0000-4000-8001-000000000000', name: 'v1', created_at: '2026-01-10T00:00:00Z' },
            { id: '00000002-0000-4000-8001-000000000000', name: 'latest', created_at: '2026-02-01T00:00:00Z' },
          ],
        }),
      ),
    );

    const { findByText } = renderWithRouterAndProject(
      <AgentVersionSelect
        projectId={PROJECT_ID}
        tool={{
          type: 'application',
          name: 'Bot',
          settings: { application_id: '00000042-0000-4000-8001-000000000000', application_version_id: '00000999-0000-4000-8001-000000000000' },
        }}
        data-testid="version-select"
      />,
      PROJECT_ID,
    );

    expect(
      await findByText('This version no longer exists. Select another one.'),
    ).toBeInTheDocument();
  });

  /* Issue 3789 — the Agent node's Version field: an agent with two versions offers both and reports the pick. */
  it('AgentVersionSelect offers both versions of an agent and reports the picked one', async () => {
    const user = userEvent.setup();
    const onVersionChange = vi.fn();
    server.use(
      http.get(`${BASE}/elitea_core/application/prompt_lib/${PROJECT_ID}/00000042-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({
          id: '00000042-0000-4000-8001-000000000000',
          name: 'Bot',
          versions: [
            { id: '00000001-0000-4000-8001-000000000000', name: 'base', created_at: '2026-12-01T00:00:00Z' },
            { id: '00000002-0000-4000-8001-000000000000', name: 'v-shallow', created_at: '2026-12-10T00:00:00Z' },
          ],
        }),
      ),
    );
    const { findByRole, findByTestId } = renderWithRouterAndProject(
      <AgentVersionSelect
        projectId={PROJECT_ID}
        onVersionChange={onVersionChange}
        tool={{ type: 'application', name: 'Bot', settings: { application_id: '00000042-0000-4000-8001-000000000000', application_version_id: '00000001-0000-4000-8001-000000000000' } }}
        data-testid="version-select"
      />,
      PROJECT_ID,
    );
    const combobox = (await findByTestId('version-select')).querySelector('[role="combobox"]') as Element;
    await vi.waitFor(() => expect(combobox).not.toHaveAttribute('aria-disabled', 'true'));
    await user.click(combobox);
    expect(await findByRole('option', { name: /base/ })).toBeInTheDocument();
    await user.click(await findByRole('option', { name: /v-shallow/ }));
    expect(onVersionChange).toHaveBeenCalledWith('00000042-0000-4000-8001-000000000000', expect.objectContaining({ id: '00000002-0000-4000-8001-000000000000' }));
  });

  it('ProjectAgentPicker attachedOnly handles attachment & wire shapes without self-disabling or duplicating and filters by search', async () => {
    const user = userEvent.setup();
    const onSelect = vi.fn();

    const { findByTestId, findByPlaceholderText, getAllByTestId, queryByText } = renderWithRouterAndProject(
      <ProjectAgentPicker
        attachedOnly
        onSelect={onSelect}
        pickerContext={{
          projectId: PROJECT_ID,
          yamlJsonObject: {
            nodes: [{ id: 'n1', type: 'agent', agent_name: 'WireAgent' }],
          },
          attachedTools: [
            {
              id: undefined,
              type: 'application',
              name: 'AttachedApp',
              settings: { application_id: '00000042-0000-4000-8001-000000000000' },
            },
            {
              id: '123',
              type: 'application',
              name: 'WireAgent',
            },
            {
              id: '456',
              type: 'application',
              name: 'SubPipe',
              agent_type: 'pipeline',
            },
          ],
        }}
        data-testid="agent-attached-picker"
      />,
      PROJECT_ID,
    );

    await user.click(await findByTestId('agent-attached-picker'));

    const options = getAllByTestId('agent-attached-picker-option');
    expect(options).toHaveLength(3);
    for (const option of options) {
      expect(option).not.toHaveAttribute('aria-disabled', 'true');
    }

    const searchInput = await findByPlaceholderText('Search agents and pipelines...');
    await user.type(searchInput, 'Attached');

    expect(getAllByTestId('agent-attached-picker-option')).toHaveLength(1);
    expect(queryByText('WireAgent')).not.toBeInTheDocument();
    expect(queryByText('SubPipe')).not.toBeInTheDocument();

    await user.click(getAllByTestId('agent-attached-picker-option')[0]!);
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ name: 'AttachedApp', id: '00000042-0000-4000-8001-000000000000', isAttached: true }));
  });

  it('ProjectToolkitPicker and ProjectToolkitsMultiPicker attachedOnly filter unused attached items by search', async () => {
    const user = userEvent.setup();

    const single = renderWithRouterAndProject(
      <ProjectToolkitPicker
        attachedOnly
        pickerContext={{
          projectId: PROJECT_ID,
          attachedTools: [
            { id: '00000001-0000-4000-8001-000000000000', type: 'github', name: 'GitHub Alpha', toolkit_name: 'gh_alpha' },
            { id: '00000002-0000-4000-8001-000000000000', type: 'jira', name: 'Jira Beta', toolkit_name: 'jira_beta' },
          ],
        }}
        data-testid="tk-attached-picker"
      />,
      PROJECT_ID,
    );

    await user.click(await single.findByTestId('tk-attached-picker'));
    expect(single.getAllByTestId('tk-attached-picker-option')).toHaveLength(2);
    await user.type(await single.findByPlaceholderText('Search toolkits...'), 'Jira');
    expect(single.getAllByTestId('tk-attached-picker-option')).toHaveLength(1);
    expect(single.queryByText('GitHub Alpha')).not.toBeInTheDocument();
    single.unmount();

    const multi = renderWithRouterAndProject(
      <ProjectToolkitsMultiPicker
        attachedOnly
        pickerContext={{
          projectId: PROJECT_ID,
          attachedTools: [
            { id: '00000001-0000-4000-8001-000000000000', type: 'github', name: 'GitHub Alpha', toolkit_name: 'gh_alpha' },
            { id: '00000002-0000-4000-8001-000000000000', type: 'mcp', name: 'Docs MCP', toolkit_name: 'docs_mcp', meta: { mcp: true } },
          ],
        }}
        data-testid="multi-attached-picker"
      />,
      PROJECT_ID,
    );

    await user.click(await multi.findByTestId('multi-attached-picker'));
    expect(multi.getAllByTestId('multi-attached-picker-option')).toHaveLength(2);
    await user.type(await multi.findByPlaceholderText('Search toolkits and MCPs...'), 'Docs');
    expect(multi.getAllByTestId('multi-attached-picker-option')).toHaveLength(1);
    expect(multi.queryByText('GitHub Alpha')).not.toBeInTheDocument();
  });
});
