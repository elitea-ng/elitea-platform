/**
 * The setup step of a team import (#4113): the archive's suggestions, the
 * person's choices, and what the import sends. The rule under test is the
 * owner's: an archive never carries an approval that applies itself.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import type { ReactElement } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { TeamImportSetupPlan } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { ImportCredentialPickerProvider } from '@/shared/lib/importCredentialPicker';
import { server } from '@/test/setup';

import type { ReadImportResult } from '../lib/importTypes';
import { parseSetupBlock, resolveSetupBlock } from '../lib/teamSetupManifest';
import { parseTeamManifest } from '../lib/teamManifest';
import { useTeamSetupChoices } from '../model/useTeamSetupChoices';
import { ImportDialog } from '../ui/ImportDialog';
import { renderHookWithProviders, renderWithProviders } from './testUtils';

const PLAN_URL = '/api/v2/elitea_core/team_import_setup/prompt_lib/:projectId';
const CAPS = { max_model_turns: 0, max_records_read: 0, max_spend: 0 };

function plan(overrides: Partial<TeamImportSetupPlan> = {}): TeamImportSetupPlan {
  return {
    approval: { mode: 'approve' },
    delegations: [
      {
        caller_import_uuid: 'lead',
        callee_import_uuid: 'impl',
        caller_name: 'Coordinator',
        callee_name: 'Implementer',
        toolkits: [
          {
            import_uuid: 'gh',
            name: 'GitHub',
            type: 'github',
            all_tools: false,
            tools: [
              { name: 'get_issue', access: 'read' },
              { name: 'create_pull_request', access: 'write' },
            ],
            allowed_targets: [],
            target_list_required: false,
          },
        ],
      },
    ],
    toolkits: [{ import_uuid: 'gh', name: 'GitHub', type: 'github', credential_fields: [{ field: 'github_configuration', types: ['github'] }], supports_always_draft: true, always_draft: true }],
    agents: [
      {
        import_uuid: 'impl',
        name: 'Implementer',
        risk_tier: 'medium',
        model_capability: 'reasoning',
        run_caps_tool_calls: 100,
        models: [
          { name: 'small', project_id: '00000000-0000-0000-0000-000000000001', matches: false },
          { name: 'thinker', project_id: '00000000-0000-0000-0000-000000000001', matches: true },
        ],
      },
      { import_uuid: 'lead', name: 'Coordinator', models: [] },
    ],
    tiers: [
      { tier: 'low', caps: { max_tool_calls: 200, ...CAPS } },
      { tier: 'medium', caps: { max_tool_calls: 120, ...CAPS } },
      { tier: 'high', caps: { max_tool_calls: 50, ...CAPS } },
      { tier: 'critical', caps: { max_tool_calls: 10, ...CAPS } },
    ],
    ...overrides,
  };
}

function teamFile(): ReadImportResult {
  return {
    document: {
      applications: [
        { entity: 'agents', import_uuid: 'lead', name: 'Coordinator', versions: [{ name: 'base', import_version_uuid: 'lead-v', tools: [{ import_uuid: 'link' }] }] },
        { entity: 'agents', import_uuid: 'impl', name: 'Implementer', versions: [{ name: 'base', import_version_uuid: 'impl-v', tools: [{ import_uuid: 'gh' }] }] },
      ],
      toolkits: [
        { entity: 'toolkits', import_uuid: 'gh', name: 'GitHub', type: 'github', settings: {} },
        { entity: 'toolkits', import_uuid: 'link', name: 'Implementer', type: 'application', settings: { import_uuid: 'impl' } },
      ],
      skills: [],
    },
    skipped: [],
    team: { name: 'Dev team', description: '', members: ['lead', 'impl'], lead: 'lead' },
  };
}

function answerPlan(answer: TeamImportSetupPlan): void {
  server.use(
    http.post(PLAN_URL, () => HttpResponse.json(answer)),
    http.post('/api/v2/elitea_core/toolkit_import_check/prompt_lib/:projectId', () => HttpResponse.json({ results: [] })),
  );
}

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('the setup block of team.yaml', () => {
  const yaml = (setup: string): string => `schema: elitea.team/v1\nname: T\nmembers:\n  - a/lead.agent.md\n  - a/impl.agent.md\n${setup}`;

  it('reads suggestions and resolves them to the uuids of the file', () => {
    const manifest = parseTeamManifest(
      yaml('setup:\n  agents:\n    - agent: a/impl.agent.md\n      risk_tier: medium\n      model_capability: reasoning\n  toolkits:\n    - toolkit: GitHub\n      always_draft: true\n'),
      'team.yaml',
    );
    const resolved = resolveSetupBlock(manifest.setup, new Map([['a/impl.agent.md', 'impl']]), [{ name: 'GitHub', importUuid: 'gh' }], 'team.yaml');
    expect(resolved).toEqual({
      agents: [{ import_uuid: 'impl', risk_tier: 'medium', model_capability: 'reasoning' }],
      toolkits: [{ import_uuid: 'gh', always_draft: true }],
    });
  });

  it('carries no approval: a key that says approved is not read', () => {
    const refs = parseSetupBlock({ approve_delegations: true, approved: true, delegations: [{ approved: true }], agents: [], toolkits: [] }, 'team.yaml', (path) => path);
    expect(JSON.stringify(refs)).not.toMatch(/approv/);
  });

  it('refuses a tier, a capability or a member the file does not hold', () => {
    expect(() => parseSetupBlock({ agents: [{ agent: 'a', risk_tier: 'extreme' }] }, 'team.yaml', (path) => path)).toThrow();
    expect(() => parseSetupBlock({ agents: [{ agent: 'a', model_capability: 'gpt-4' }] }, 'team.yaml', (path) => path)).toThrow();
    const refs = parseSetupBlock({ agents: [{ agent: 'a/missing.agent.md' }] }, 'team.yaml', (path) => path);
    expect(() => resolveSetupBlock(refs, new Map(), [], 'team.yaml')).toThrow();
  });

  it('stays optional: an old team.yaml has none', () => {
    expect(parseTeamManifest(yaml(''), 'team.yaml').setup).toBeUndefined();
  });
});

describe('the choices', () => {
  it('start unapproved and prefill the suggestions: the tier, the matching model, always-draft', () => {
    const { result } = renderHookWithProviders(() => useTeamSetupChoices(plan(), new Set()));
    expect(result.current.approve).toBe(false);
    expect(result.current.setup.approve_delegations).toBe(false);
    expect(result.current.tierOf('impl')).toBe('medium');
    expect(result.current.modelOf('impl')?.name).toBe('thinker');
    expect(result.current.draftOf('gh')).toBe(true);
    expect(result.current.missingCredentials).toEqual(['GitHub']);
  });

  it('never send an approval for a person who may not give one, even when it was ticked', () => {
    const { result, rerender } = renderHookWithProviders(() => useTeamSetupChoices(plan({ approval: { mode: 'none', reason: 'no_right' } }), new Set()));
    result.current.setApprove(true);
    rerender(undefined);
    expect(result.current.approve).toBe(false);
    expect(result.current.setup.approve_delegations).toBe(false);
  });

  it('take no credential for a toolkit replaced by an existing one', () => {
    const { result } = renderHookWithProviders(() => useTeamSetupChoices(plan(), new Set(['gh'])));
    expect(result.current.missingCredentials).toEqual([]);
    expect(result.current.setup.toolkits).toEqual([]);
  });
});

describe('the setup step in the import dialog', () => {
  it('lists the grant with read and write apart, and the approval box starts empty', async () => {
    answerPlan(plan());
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={vi.fn()} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    const delegation = await screen.findByTestId('agents-setup-delegation');
    expect(delegation).toHaveTextContent('Coordinator may call Implementer');
    expect(delegation).toHaveTextContent('Read: get_issue');
    expect(delegation).toHaveTextContent('Write: create_pull_request');
    expect(within(screen.getByTestId('agents-setup-approve')).getByRole('checkbox', { name: 'Approve these 1 delegation grants' })).not.toBeChecked();
    expect(screen.getAllByTestId('agents-setup-cap')[0]).toHaveTextContent('At most 120 tool calls');
    expect(screen.getByTestId('agents-setup-no-credential')).toBeInTheDocument();
  });

  it('imports with no approval unless the person ticks the box', async () => {
    answerPlan(plan());
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({ status: 201, result: {}, errors: undefined });
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    await screen.findByTestId('agents-setup-delegation');
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalledTimes(1));
    const first = onImport.mock.calls[0]?.[0] as { setup: { approve_delegations: boolean } };
    expect(first.setup.approve_delegations).toBe(false);
  });

  it('sends the approval after the person ticks the box', async () => {
    answerPlan(plan());
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({ status: 201, result: {}, errors: undefined });
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    await user.click(within(await screen.findByTestId('agents-setup-approve')).getByRole('checkbox'));
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalledTimes(1));
    const sent = onImport.mock.calls[0]?.[0] as { setup: { approve_delegations: boolean; agents: { import_uuid: string; risk_tier?: string; model?: { name: string } }[] } };
    expect(sent.setup.approve_delegations).toBe(true);
    const impl = sent.setup.agents.find((agent) => agent.import_uuid === 'impl');
    expect(impl?.risk_tier).toBe('medium');
    expect(impl?.model?.name).toBe('thinker');
  });

  it('turns the box off and says who approves for a person without the right', async () => {
    answerPlan(plan({ approval: { mode: 'none', reason: 'no_right' } }));
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={vi.fn()} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    const box = await screen.findByTestId('agents-setup-approve');
    expect(within(box).getByRole('checkbox')).toBeDisabled();
    expect(screen.getByTestId('agents-setup-delegations')).toHaveTextContent('Review delegation');
  });

  it('words the box "Request approval" under the governed profile', async () => {
    answerPlan(plan({ approval: { mode: 'request' } }));
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={vi.fn()} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    expect(await screen.findByRole('checkbox', { name: 'Request approval of these 1 delegation grants' })).toBeEnabled();
  });

  it('lets the import go on without the step when the setup cannot be read, and sends no setup', async () => {
    server.use(
      http.post(PLAN_URL, () => HttpResponse.json({ error: 'The setup could not be read.' }, { status: 500 })),
      http.post('/api/v2/elitea_core/toolkit_import_check/prompt_lib/:projectId', () => HttpResponse.json({ results: [] })),
    );
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({ status: 201, result: {}, errors: undefined });
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    expect(await screen.findByTestId('agents-setup-failed')).toHaveTextContent('Nothing is approved');
    await waitFor(() => expect(screen.getByTestId('agents-import-confirm')).toBeEnabled());
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalledTimes(1));
    const only = onImport.mock.calls[0]?.[0] as { setup?: unknown };
    expect(only.setup).toBeUndefined();
  });

  it('does not carry a tick, a tier or a credential from one file to the next, nor from a file opened twice', async () => {
    answerPlan(plan());
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({ status: 201, result: {}, errors: undefined });
    const dialog = (pending: ReadImportResult | undefined): ReactElement => (
      <ImportDialog pending={pending} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />
    );
    const view = renderWithProviders(dialog(teamFile()));
    await user.click(within(await screen.findByTestId('agents-setup-approve')).getByRole('checkbox'));
    expect(within(screen.getByTestId('agents-setup-approve')).getByRole('checkbox')).toBeChecked();
    view.rerender(dialog(undefined));
    view.rerender(dialog(teamFile()));
    expect(within(await screen.findByTestId('agents-setup-approve')).getByRole('checkbox')).not.toBeChecked();
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalledTimes(1));
    const first = onImport.mock.calls[0]?.[0] as { setup: { approve_delegations: boolean } };
    expect(first.setup.approve_delegations).toBe(false);
    // The very same file object, opened again after a close, starts clean too.
    const same = teamFile();
    view.rerender(dialog(same));
    await user.click(within(await screen.findByTestId('agents-setup-approve')).getByRole('checkbox'));
    view.rerender(dialog(undefined));
    view.rerender(dialog(same));
    expect(within(await screen.findByTestId('agents-setup-approve')).getByRole('checkbox')).not.toBeChecked();
  });

  it('sends the draft setting it shows: on when the plan says the file has it on', async () => {
    answerPlan(plan());
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({ status: 201, result: {}, errors: undefined });
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    await screen.findByTestId('agents-setup-always-draft');
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalledTimes(1));
    const sent = onImport.mock.calls[0]?.[0] as { setup: { toolkits: { import_uuid: string; always_draft?: boolean }[] } };
    expect(sent.setup.toolkits.find((toolkit) => toolkit.import_uuid === 'gh')?.always_draft).toBe(true);
  });

  it('asks for the plan of the file as it will be imported: a reused toolkit goes to the plan', async () => {
    const asked: { toolkits?: { use_existing_toolkit_id?: string }[] }[] = [];
    server.use(
      http.post(PLAN_URL, async ({ request }) => {
        asked.push((await request.json()) as (typeof asked)[number]);
        return HttpResponse.json(plan());
      }),
      http.post('/api/v2/elitea_core/toolkit_import_check/prompt_lib/:projectId', () =>
        HttpResponse.json({
          results: [{ import_uuid: 'gh', matches: [{ id: 'tk-1', name: 'GitHub', type: 'github', created_at: '2026-03-04T10:00:00Z', connected: true, differences: [], missing_tools: [], can_use: true }] }],
        }),
      ),
    );
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={vi.fn()} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    await waitFor(() => expect(asked.some((body) => (body.toolkits ?? []).some((toolkit) => toolkit.use_existing_toolkit_id === 'tk-1'))).toBe(true));
  });

  it('offers no model for a pipeline member', async () => {
    const base = plan();
    answerPlan({ ...base, agents: [{ import_uuid: 'impl', name: 'Flow', models: [] }] });
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={vi.fn()} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    await screen.findByTestId('agents-setup-agent');
    expect(screen.queryByText('Model')).not.toBeInTheDocument();
  });

  it('draws the page picker for each credential field and marks the toolkit while none is chosen', async () => {
    answerPlan(plan());
    renderWithProviders(
      <ImportCredentialPickerProvider render={(field) => <div data-testid="picker">{`${field.label}: ${field.configurationTypes.join(',')}`}</div>}>
        <ImportDialog pending={teamFile()} isImporting={false} onImport={vi.fn()} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />
      </ImportCredentialPickerProvider>,
    );
    expect(await screen.findByTestId('picker')).toHaveTextContent('Credential for GitHub: github');
    expect(screen.getByTestId('agents-setup-no-credential')).toBeInTheDocument();
  });

  it('does not say approved when the approver held back part of the grant', async () => {
    answerPlan(plan());
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({
      status: 201,
      result: {},
      errors: undefined,
      setup: {
        delegations: [{ caller_application_id: 'c1', callee_application_id: 'c2', state: 'pending', reason: 'items_withheld', approver_hint: 'another_person' }],
        toolkits: [],
        agents: [{ import_uuid: 'lead', application_id: 'c1', risk_tier: 'low' }],
      },
    });
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    await screen.findByTestId('agents-setup-delegation');
    await user.click(screen.getByTestId('agents-import-confirm'));
    const result = await screen.findByTestId('agents-setup-result');
    expect(result).toHaveTextContent('only part of what the agent it calls holds');
    expect(result).not.toHaveTextContent('Approved:');
  });

  it('shows the grants still pending after the import, and where they are approved', async () => {
    answerPlan(plan());
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({
      status: 201,
      result: {},
      errors: undefined,
      setup: {
        delegations: [{ caller_application_id: 'c1', callee_application_id: 'c2', state: 'pending', reason: 'not_asked', approver_hint: 'editor_of_caller' }],
        toolkits: [{ import_uuid: 'gh', toolkit_id: 't1', credential_state: 'missing' }],
        agents: [{ import_uuid: 'lead', application_id: 'c1', risk_tier: 'low' }],
      },
    });
    renderWithProviders(<ImportDialog pending={teamFile()} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
    await screen.findByTestId('agents-setup-delegation');
    await user.click(screen.getByTestId('agents-import-confirm'));
    const result = await screen.findByTestId('agents-setup-result');
    expect(result).toHaveTextContent('Review delegation');
    expect(result).toHaveTextContent('Coordinator');
    expect(screen.getByTestId('agents-setup-missing')).toHaveTextContent('GitHub');
  });
});
