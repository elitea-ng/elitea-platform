/**
 * The Agent policies page (#4201): the small agent sections of Configuration,
 * under server-declared groups, one Save per group.
 *
 * Each test asserts what a control PRODUCED (the request) or what the SERVER
 * placed, never a client list of section ids: a placement the client decided
 * would drift from `config_schemas.go` the first time a section was added.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { groupPolicySections, AdminAgentPolicies } from './AgentPolicies';
import { AdminConfiguration } from './Configuration';
import { renderAdminRoute } from './__tests__/testRouter';
import { enabledWriteControls, findViewOnlyNotice, serveConsoleLevel } from './__tests__/viewOnly';

interface Put {
  readonly section: string;
  readonly values: Record<string, unknown>;
}

let puts: Put[] = [];
let refuse: string | undefined;

const policy = (id: string, title: string, group: string | undefined, extra: Record<string, unknown> = {}) => ({
  id,
  title,
  page: 'agent_policies',
  ...(group === undefined ? {} : { group }),
  fields: [{ key: `${id}_value`, type: 'integer', title: `${title} value`, default: 1 }],
  ...extra,
});

/** The 17 sections `config_schemas.go` tags, in its order, plus two Configuration ones. */
const POLICIES = [
  policy('run_caps', 'Run Caps', 'limits'),
  policy('delegation', 'Delegation', 'limits'),
  policy('agents', 'Agent tools', 'limits'),
  policy('proactivity', 'Proactive agents', 'limits'),
  policy('approvals', 'Approvals', 'approvals'),
  policy('approval_policy', 'Approval Policy', 'approvals'),
  policy('notifications', 'Notifications', 'approvals'),
  policy('ai_disclosure', 'AI Disclosure', 'approvals', { level: 'read' }),
  policy('platform_preamble', 'Platform Preamble', 'content'),
  policy('agent_lifecycle', 'Agent Lifecycle', 'content'),
  policy('credential_review', 'Credential Review', 'content'),
  policy('code_packages', 'Code Packages', 'runtime'),
  policy('browser', 'Cloud Browser', 'runtime'),
  policy('remote_agents', 'Remote Agents', 'runtime'),
  policy('catalogue', 'Connector Catalogue', 'runtime', { fields: [{ key: 'mode', type: 'string', title: 'Mode' }] }),
  policy('worker_egress', 'Worker Egress', 'runtime', { unavailable_reason: 'withheld on this deployment' }),
  policy('circuit_breaker', 'Circuit Breaker', 'runtime'),
];

const CONFIGURATION = [
  { id: 'web_search', title: 'Web Search', fields: [{ key: 'search_on', type: 'boolean', title: 'Search on' }] },
  { id: 'analytics', title: 'Analytics', fields: [{ key: 'analytics_on', type: 'boolean', title: 'Analytics on' }] },
];

function serve(sections: readonly unknown[]): void {
  server.use(
    http.get('*/admin/plugin_config_schemas/administration', () => HttpResponse.json({ sections })),
    http.get('*/admin/plugin_config_values/administration/:section', ({ params }) =>
      HttpResponse.json({ values: { [`${String(params['section'])}_value`]: 5 } }),
    ),
    http.put('*/admin/plugin_config_values/administration/:section', async ({ request, params }) => {
      const section = String(params['section']);
      puts.push({ section, values: ((await request.json()) as { values: Record<string, unknown> }).values });
      return refuse === section
        ? HttpResponse.json({ error: 'must be at most 10' }, { status: 400 })
        : HttpResponse.json({ saved: true, values: {} });
    }),
  );
}

beforeEach(() => {
  puts = [];
  refuse = undefined;
  serveConsoleLevel('write', 'agent-policies');
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

const group = (id: string) => screen.getByTestId(`admin-agent-policies-group-${id}`);

describe('the Agent policies page', () => {
  it('lists exactly the sections the server tagged, under the server groups', async () => {
    serve([...CONFIGURATION, ...POLICIES]);
    renderAdminRoute(<AdminAgentPolicies />);

    expect(await screen.findByRole('heading', { name: 'Limits and delegation' })).toBeInTheDocument();
    const shown = screen.getAllByRole('heading', { level: 3 }).map((heading) => heading.textContent);
    expect(shown).toEqual(POLICIES.map((entry) => entry.title));
    expect(screen.queryByRole('heading', { name: 'Web Search' })).toBeNull();
    expect(within(group('limits')).getAllByRole('heading', { level: 3 })).toHaveLength(4);
    expect(within(group('runtime')).getAllByRole('heading', { level: 3 })).toHaveLength(6);
  });

  it('shows the server reason for a withheld section and no control for it', async () => {
    serve(POLICIES);
    renderAdminRoute(<AdminAgentPolicies />);

    expect(await screen.findByTestId('admin-agent-policy-unavailable-worker_egress')).toHaveTextContent(
      'withheld on this deployment',
    );
    expect(screen.queryByLabelText('Worker Egress value')).toBeNull();
  });

  it('lists a section whose group this build has no heading for under "Other policies"', async () => {
    // What a section added on the server (ADR-0064 F.5's `agentic_administration`)
    // looks like to a client that has never heard of it: tagged to the page, no
    // group this build knows. It must render, with its own form, without the
    // client naming it anywhere.
    serve([policy('agentic_administration', 'Agentic administration', undefined), ...POLICIES.slice(0, 1)]);
    renderAdminRoute(<AdminAgentPolicies />);

    const other = await screen.findByTestId('admin-agent-policies-group-other');
    expect(within(other).getByRole('heading', { name: 'Agentic administration' })).toBeInTheDocument();
    expect(await within(other).findByLabelText('Agentic administration value')).toHaveValue(5);
  });

  it('saves one group at a time: one PUT per changed section, with only its changed key', async () => {
    serve(POLICIES);
    renderAdminRoute(<AdminAgentPolicies />);
    const limits = await screen.findByTestId('admin-agent-policies-group-limits');
    const runCaps = await within(limits).findByLabelText('Run Caps value');
    const delegation = await within(limits).findByLabelText('Delegation value');
    const approvalsSave = within(group('approvals')).getByRole('button', { name: 'Save' });
    const save = within(limits).getByRole('button', { name: 'Save' });
    expect(save).toBeDisabled();

    await userEvent.clear(runCaps);
    await userEvent.type(runCaps, '7');
    await userEvent.clear(delegation);
    await userEvent.type(delegation, '9');
    expect(save).toBeEnabled();
    expect(approvalsSave).toBeDisabled();
    await userEvent.click(save);

    await waitFor(() => expect(puts).toHaveLength(2));
    expect(puts).toEqual([
      { section: 'run_caps', values: { run_caps_value: 7 } },
      { section: 'delegation', values: { delegation_value: 9 } },
    ]);
    expect(await within(limits).findByTestId('admin-agent-policies-saved-limits')).toBeInTheDocument();
  });

  it('stops at the first refusal, names its section and keeps the others unsent', async () => {
    refuse = 'run_caps';
    serve(POLICIES);
    renderAdminRoute(<AdminAgentPolicies />);
    const limits = await screen.findByTestId('admin-agent-policies-group-limits');
    const runCaps = await within(limits).findByLabelText('Run Caps value');
    const delegation = await within(limits).findByLabelText('Delegation value');
    await userEvent.clear(runCaps);
    await userEvent.type(runCaps, '70');
    await userEvent.clear(delegation);
    await userEvent.type(delegation, '9');
    await userEvent.click(within(limits).getByRole('button', { name: 'Save' }));

    expect(await within(limits).findByTestId('admin-agent-policies-error-limits')).toHaveTextContent(
      'Run Caps: must be at most 10',
    );
    expect(puts.map((put) => put.section)).toEqual(['run_caps']);
  });

  it('leaves a section the caller may only read out of the save', async () => {
    serve(POLICIES);
    renderAdminRoute(<AdminAgentPolicies />);
    const approvals = await screen.findByTestId('admin-agent-policies-group-approvals');

    expect(await within(approvals).findByLabelText('AI Disclosure value')).toBeDisabled();
    expect(await within(approvals).findByLabelText('Approvals value')).toBeEnabled();
    expect(within(approvals).getByTestId('admin-configuration-section-view-only')).toBeInTheDocument();
  });

  it('says so when the caller reads none of the sections', async () => {
    serve(CONFIGURATION);
    renderAdminRoute(<AdminAgentPolicies />);

    expect(await screen.findByTestId('admin-agent-policies-empty')).toBeInTheDocument();
  });
});

describe('the Agent policies page at the read level', () => {
  it('disables every control and sends nothing', async () => {
    serveConsoleLevel('read', 'agent-policies');
    serve(POLICIES);
    renderAdminRoute(<AdminAgentPolicies />);

    await findViewOnlyNotice();
    await screen.findByLabelText('Run Caps value');
    await waitFor(() => expect(screen.getByLabelText('Run Caps value')).toBeDisabled());
    expect(enabledWriteControls()).toEqual([]);
    expect(puts).toEqual([]);
  });
});

describe('Configuration beside the Agent policies page', () => {
  it('lists no section the server placed on the Agent policies page', async () => {
    serve([...CONFIGURATION, ...POLICIES]);
    renderAdminRoute(<AdminConfiguration />);

    await screen.findByRole('button', { name: /Web Search/ });
    const nav = screen.getByRole('navigation', { name: 'Configuration sections' });
    const rows = within(nav).getAllByRole('button').map((row) => row.textContent);
    expect(rows).toHaveLength(CONFIGURATION.length);
    for (const entry of POLICIES) expect(rows.some((row) => row?.includes(entry.title))).toBe(false);
  });
});

describe('groupPolicySections', () => {
  it('keeps the server order inside a group and drops the empty groups', () => {
    const groups = groupPolicySections(POLICIES.filter((entry) => entry.group !== 'content'));
    expect(groups.map((entry) => entry.id)).toEqual(['limits', 'approvals', 'runtime']);
    expect(groups[0]?.sections.map((entry) => entry.id)).toEqual(['run_caps', 'delegation', 'agents', 'proactivity']);
  });
});
