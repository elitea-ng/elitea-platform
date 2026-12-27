/**
 * The Agent rules page (#4201, #4788): the small agent sections of Configuration,
 * under server-declared groups, each one the shared form with its own Save.
 *
 * Each test asserts what a control PRODUCED (the request) or what the SERVER
 * placed, never a client list of section ids: a placement the client decided
 * would drift from `config_schemas.go` the first time a section was added.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { groupPolicySections, AdminAgentPolicies } from './AgentPolicies';
import { AdminConfiguration } from './Configuration';
import { renderAdminRoute, renderAdminRouteAt } from './__tests__/testRouter';
import { enabledWriteControls, serveConsoleLevel } from './__tests__/viewOnly';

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

/** The 17 sections `config_schemas.go` tags, in its order, and the three that joined the page in #4788. */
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
  // Placed by the web app's table: the server does not tag these three (#4788).
  policy('agent_publishing', 'Agent Publishing', undefined, { page: undefined }),
  policy('skill_publishing', 'Skill Publishing', undefined, { page: undefined }),
  policy('code_packages', 'Code Packages', 'runtime'),
  policy('browser', 'Cloud Browser', 'runtime'),
  policy('remote_agents', 'Remote Agents', 'runtime'),
  policy('catalogue', 'Connector Catalogue', 'runtime', { fields: [{ key: 'mode', type: 'string', title: 'Mode' }] }),
  policy('worker_egress', 'Worker Egress', 'runtime', { unavailable_reason: 'withheld on this deployment' }),
  policy('guardrails', 'Guardrails', undefined, { page: undefined }),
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

const tabsOf = () => within(screen.getByTestId('admin-agent-policies-tabs')).getAllByRole('tab').map((tab) => tab.textContent);
const sectionTitles = () => screen.getAllByRole('heading', { level: 2 }).map((heading) => heading.textContent);

describe('the Agent rules page', () => {
  it('has one tab per server group, with short names and at most six sections each', async () => {
    serve([...CONFIGURATION, ...POLICIES]);
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');

    await screen.findByTestId('admin-agent-policies-tabs');
    expect(tabsOf()).toEqual(['Limits', 'Approvals', 'Publishing and instructions', 'Toolkits and runtime']);
    for (const entry of groupPolicySections(POLICIES)) expect(entry.sections.length).toBeLessThanOrEqual(6);
    // The first tab is open: its four sections, no Save button on an untouched page.
    expect(await screen.findByRole('heading', { name: 'Run Caps' })).toBeInTheDocument();
    expect(sectionTitles()).toEqual(['Run Caps', 'Delegation', 'Agent tools', 'Proactive agents']);
    expect(screen.queryByRole('heading', { name: 'Web Search' })).toBeNull();
    expect(screen.queryAllByRole('button', { name: /^Save/ })).toEqual([]);
  });

  it('opens the tab named in the address, and a click on a tab writes it there', async () => {
    serve(POLICIES);
    const view = await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies?tab=runtime');

    expect(await screen.findByRole('heading', { name: 'Guardrails' })).toBeInTheDocument();
    expect(screen.getByTestId('admin-agent-policies-group-runtime')).toBeInTheDocument();
    expect(sectionTitles()).toEqual(['Code Packages', 'Cloud Browser', 'Remote Agents', 'Connector Catalogue', 'Worker Egress', 'Guardrails']);

    await userEvent.click(screen.getByRole('tab', { name: 'Approvals' }));
    expect(await screen.findByRole('heading', { name: 'Approval Policy' })).toBeInTheDocument();
    expect(view.location().search).toContain('tab=approvals');
    expect(screen.queryByRole('heading', { name: 'Guardrails' })).toBeNull();
  });

  it('opens the tab that holds a section a link names, and scrolls to it', async () => {
    serve(POLICIES);
    window.location.hash = '#skill_publishing';
    const scrolled = vi.fn();
    Element.prototype.scrollIntoView = scrolled;
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');

    expect(await screen.findByRole('heading', { name: 'Skill Publishing' })).toBeInTheDocument();
    expect(screen.getByTestId('admin-agent-policies-group-content')).toBeInTheDocument();
    await waitFor(() => expect(scrolled).toHaveBeenCalled());
    window.location.hash = '';
  });

  it('keeps a linked section in view while the page above it grows, and stops when the person scrolls', async () => {
    serve(POLICIES);
    window.location.hash = '#skill_publishing';
    const scrolled = vi.fn();
    Element.prototype.scrollIntoView = scrolled;
    let grow: () => void = () => undefined;
    const original = globalThis.ResizeObserver;
    globalThis.ResizeObserver = class {
      constructor(callback: () => void) {
        grow = callback;
      }
      observe(): void {}
      unobserve(): void {}
      disconnect(): void {}
    } as unknown as typeof ResizeObserver;
    try {
      await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');
      await waitFor(() => expect(scrolled).toHaveBeenCalled());
      const before = scrolled.mock.calls.length;
      grow();
      expect(scrolled.mock.calls.length).toBe(before + 1);
      window.dispatchEvent(new Event('wheel'));
      grow();
      expect(scrolled.mock.calls.length).toBe(before + 1);
    } finally {
      globalThis.ResizeObserver = original;
      window.location.hash = '';
    }
  });

  it('shows the server reason for a withheld section and no control for it', async () => {
    serve(POLICIES);
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies?tab=runtime');

    expect(
      await within(await screen.findByTestId('admin-section-worker_egress')).findByTestId('admin-configuration-unavailable'),
    ).toHaveTextContent('withheld on this deployment');
    expect(screen.queryByLabelText('Worker Egress value')).toBeNull();
  });

  it('lists a section whose group this build has no tab for under "Other"', async () => {
    // A section added on the server that this build has never heard of: tagged to
    // the page, no group it knows. It must render with its own form.
    serve([policy('agentic_administration', 'Agentic administration', undefined), ...POLICIES.slice(0, 1)]);
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies?tab=other');

    const other = await screen.findByTestId('admin-agent-policies-group-other');
    expect(within(other).getByRole('heading', { name: 'Agentic administration' })).toBeInTheDocument();
    expect(await within(other).findByLabelText('Agentic administration value')).toHaveValue(5);
  });

  it('shows Save and Discard only for a section with changes, and names the section in them', async () => {
    serve(POLICIES);
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');
    const runCapsSection = await screen.findByTestId('admin-section-run_caps');
    const runCaps = await within(runCapsSection).findByLabelText('Run Caps value');
    expect(screen.queryAllByRole('button', { name: /^(Save|Discard)/ })).toEqual([]);

    await userEvent.clear(runCaps);
    await userEvent.type(runCaps, '7');

    // Only the edited section grows a bar, and a screen reader hears whose it is.
    expect(within(runCapsSection).getByRole('button', { name: 'Save — Run Caps' })).toBeEnabled();
    expect(within(runCapsSection).getByRole('button', { name: 'Discard — Run Caps' })).toBeEnabled();
    expect(screen.getAllByRole('button', { name: /^Save/ })).toHaveLength(1);

    await userEvent.click(within(runCapsSection).getByRole('button', { name: 'Discard — Run Caps' }));
    expect(screen.queryAllByRole('button', { name: /^(Save|Discard)/ })).toEqual([]);
  });

  it('asks once before a tab change drops edits, and "stay" keeps the tab and both drafts', async () => {
    serve(POLICIES);
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(false);
    const view = await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');
    for (const title of ['Run Caps', 'Delegation']) {
      const field = await within(await screen.findByTestId(`admin-section-${title === 'Run Caps' ? 'run_caps' : 'delegation'}`)).findByLabelText(`${title} value`);
      await userEvent.clear(field);
      await userEvent.type(field, '9');
    }
    await userEvent.click(screen.getByRole('tab', { name: 'Approvals' }));
    expect(ask).toHaveBeenCalledTimes(1);
    expect(view.location().search).not.toContain('tab=approvals');
    expect(screen.getByLabelText('Run Caps value')).toHaveValue(9);
    expect(screen.getByLabelText('Delegation value')).toHaveValue(9);
    ask.mockReturnValue(true);
    await userEvent.click(screen.getByRole('tab', { name: 'Approvals' }));
    expect(ask).toHaveBeenCalledTimes(2);
    expect(await screen.findByRole('heading', { name: 'Approval Policy' })).toBeInTheDocument();
  });

  it('saves one section at a time, with only its changed key', async () => {
    serve(POLICIES);
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');
    const runCapsSection = await screen.findByTestId('admin-section-run_caps');
    const runCaps = await within(runCapsSection).findByLabelText('Run Caps value');
    const delegationSection = await screen.findByTestId('admin-section-delegation');
    const delegation = await within(delegationSection).findByLabelText('Delegation value');

    await userEvent.clear(runCaps);
    await userEvent.type(runCaps, '7');
    await userEvent.clear(delegation);
    await userEvent.type(delegation, '9');
    await userEvent.click(within(runCapsSection).getByRole('button', { name: 'Save — Run Caps' }));

    await waitFor(() => expect(puts).toHaveLength(1));
    // The other section's edit stays a draft: it has its own Save.
    expect(puts).toEqual([{ section: 'run_caps', values: { run_caps_value: 7 } }]);
    expect(await within(runCapsSection).findByTestId('admin-configuration-saved')).toBeInTheDocument();
    // The Save bar is gone: the focus moves to the message, not to nothing.
    await waitFor(() => expect(within(runCapsSection).getByTestId('admin-configuration-saved')).toHaveFocus());
    expect(within(delegationSection).getByRole('button', { name: 'Save — Delegation' })).toBeEnabled();
  });

  it('shows a refusal in the section that was refused, and nowhere else', async () => {
    refuse = 'run_caps';
    serve(POLICIES);
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');
    const runCapsSection = await screen.findByTestId('admin-section-run_caps');
    const runCaps = await within(runCapsSection).findByLabelText('Run Caps value');
    await userEvent.clear(runCaps);
    await userEvent.type(runCaps, '70');
    await userEvent.click(within(runCapsSection).getByRole('button', { name: 'Save — Run Caps' }));

    expect(await within(runCapsSection).findByTestId('admin-configuration-error')).toHaveTextContent('must be at most 10');
    expect(within(await screen.findByTestId('admin-section-delegation')).queryByTestId('admin-configuration-error')).toBeNull();
    expect(puts.map((put) => put.section)).toEqual(['run_caps']);
  });

  it('leaves a section the caller may only read without a Save bar', async () => {
    serve(POLICIES);
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies?tab=approvals');
    const approvals = await screen.findByTestId('admin-agent-policies-group-approvals');

    expect(await within(approvals).findByLabelText('AI Disclosure value')).toBeDisabled();
    expect(await within(approvals).findByLabelText('Approvals value')).toBeEnabled();
    const disclosure = screen.getByTestId('admin-section-ai_disclosure');
    expect(within(disclosure).getByTestId('admin-configuration-section-view-only')).toBeInTheDocument();
    expect(within(disclosure).queryByRole('button', { name: /^Save/ })).toBeNull();
  });

  it('says so when the caller reads none of the sections', async () => {
    serve(CONFIGURATION);
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');

    expect(await screen.findByTestId('admin-agent-policies-empty')).toBeInTheDocument();
  });
});

describe('the Agent rules page at the read level', () => {
  it('disables every control, shows no Save and sends nothing', async () => {
    // The level is the section's own: the server answers `read` for each section the caller may not save.
    serve(POLICIES.map((entry) => ({ ...entry, level: 'read' })));
    await renderAdminRouteAt(<AdminAgentPolicies />, '/agent-policies');

    expect((await screen.findAllByTestId('admin-configuration-section-view-only')).length).toBeGreaterThan(0);
    await screen.findByLabelText('Run Caps value');
    await waitFor(() => expect(screen.getByLabelText('Run Caps value')).toBeDisabled());
    expect(enabledWriteControls()).toEqual([]);
    expect(screen.queryAllByRole('button', { name: /^Save/ })).toEqual([]);
    expect(puts).toEqual([]);
  });
});

describe('Configuration beside the Agent rules page', () => {
  it('lists no section the server placed on the Agent rules page', async () => {
    serve([...CONFIGURATION, ...POLICIES]);
    renderAdminRoute(<AdminConfiguration />);

    await screen.findByRole('button', { name: /Analytics/ });
    const nav = screen.getByRole('navigation', { name: 'Configuration sections' });
    const rows = within(nav).getAllByRole('button').map((row) => row.textContent);
    // Web Search is a setting of Providers and models now (#4788).
    expect(rows).toEqual(['Analytics']);
    for (const entry of POLICIES) expect(rows.some((row) => row?.includes(entry.title))).toBe(false);
  });
});

describe('groupPolicySections', () => {
  it('keeps the server order inside a group and drops the empty groups', () => {
    const groups = groupPolicySections(POLICIES.filter((entry) => entry.group !== 'content' && !entry.id.endsWith('_publishing')));
    expect(groups.map((entry) => entry.id)).toEqual(['limits', 'approvals', 'runtime']);
    expect(groups[0]?.sections.map((entry) => entry.id)).toEqual(['run_caps', 'delegation', 'agents', 'proactivity']);
  });
});
