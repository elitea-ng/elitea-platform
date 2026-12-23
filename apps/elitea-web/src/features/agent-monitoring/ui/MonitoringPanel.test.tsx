/**
 * Settings › Monitoring (issue 4129): an editor reads and is offered nothing
 * to change, a project admin adds, changes and removes, the page says why
 * nothing is evaluated, a server refusal is shown, and the list shows figures
 * and codes only.
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { MonitoringAgent, MonitoringOverview } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { MonitoringConsentCard } from './MonitoringConsentCard';
import { MonitoringPanel } from './MonitoringPanel';

const BASE = '/api/v2';
const ROOT = `${BASE}/projects/:projectId/agent_monitoring`;

function agent(overrides: Partial<MonitoringAgent> = {}): MonitoringAgent {
  return {
    application_id: 41,
    name: 'Triage',
    mode: 'history',
    status: 'passed',
    score: 84.4,
    trend: [
      { run_id: 1, mode: 'history', score: 80, finished_at: '2026-12-01T10:00:00Z' },
      { run_id: 2, mode: 'history', score: 84.4, finished_at: '2026-12-02T10:00:00Z' },
    ],
    last_run_id: 2,
    last_run_at: '2026-12-02T10:00:00Z',
    judged_turns: 12,
    updated_at: '2026-12-02T10:00:00Z',
    ...overrides,
  };
}

function overview(overrides: Partial<MonitoringOverview> = {}): MonitoringOverview {
  return {
    platform_enabled: true,
    consent: { state: 'granted', active: true, decided_at: '2026-12-01T10:00:00Z' },
    caps: {
      lookback_days: 30,
      max_turns_per_agent: 100,
      max_turns_per_conversation: 5,
      max_user_share_percent: 30,
      min_turns: 10,
      max_judged_turns_per_project_per_day: 200,
      max_watched_agents: 25,
      reevaluate_days: 7,
    },
    watched_limit: 25,
    can_manage: true,
    can_consent: true,
    agents: [agent()],
    ...overrides,
  };
}

function mock(current: MonitoringOverview): { watched: unknown[]; removed: string[]; consent: unknown[] } {
  const record = { watched: [] as unknown[], removed: [] as string[], consent: [] as unknown[] };
  server.use(
    http.get(ROOT, () => HttpResponse.json(current)),
    http.get(`${BASE}/elitea_core/applications/prompt_lib/:projectId`, () =>
      HttpResponse.json({ rows: [{ id: 52, name: 'Writer', project_id: 7 }], total: 1 }),
    ),
    http.put(`${ROOT}/agents/:applicationId`, async ({ request, params }) => {
      record.watched.push({ id: params['applicationId'], ...((await request.json()) as object) });
      return HttpResponse.json(agent({ application_id: Number(params['applicationId']) }));
    }),
    http.delete(`${ROOT}/agents/:applicationId`, ({ params }) => {
      record.removed.push(String(params['applicationId']));
      return new HttpResponse(null, { status: 204 });
    }),
    http.put(`${ROOT}/consent`, async ({ request }) => {
      record.consent.push(await request.json());
      return HttpResponse.json({ platform_enabled: true, consent: current.consent });
    }),
  );
  return record;
}

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('MonitoringPanel', () => {
  it('shows an editor the list and offers nothing to change', async () => {
    mock(overview({ can_manage: false, can_consent: false }));
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    expect(await screen.findByTestId('agent-monitoring-row-41')).toBeInTheDocument();
    expect(screen.getByTestId('agent-monitoring-readonly')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-monitoring-add')).toBeNull();
    expect(screen.queryByTestId('agent-monitoring-remove-41')).toBeNull();
    expect(screen.queryByTestId('agent-monitoring-mode-41')).toBeNull();
    expect(screen.getByTestId('agent-monitoring-score-41')).toHaveTextContent('84');
    expect(screen.getByTestId('agent-monitoring-trend-41')).toHaveTextContent('80 · 84');
  });

  it('lets an admin change the mode and remove, and sends exactly that', async () => {
    const record = mock(overview());
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    await screen.findByTestId('agent-monitoring-row-41');
    await userEvent.click(screen.getByTestId('agent-monitoring-remove-41'));
    await waitFor(() => expect(record.removed).toEqual(['41']));
    await userEvent.click(within41Mode());
    await userEvent.click(await screen.findByRole('option', { name: 'Hybrid' }));
    await waitFor(() => expect(record.watched).toEqual([{ id: '41', mode: 'hybrid' }]));
  });

  it('adds an agent picked from the project search in Live mode', async () => {
    const record = mock(overview({ agents: [] }));
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    expect(await screen.findByTestId('agent-monitoring-empty')).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('agent-monitoring-add'));
    await userEvent.click(await screen.findByTestId('agent-monitoring-add-52'));
    await waitFor(() => expect(record.watched).toEqual([{ id: '52', mode: 'live' }]));
  });

  it('says why nothing is evaluated when the consent is not active', async () => {
    mock(
      overview({
        consent: { state: 'none', active: false, inactive_reason: 'consent_missing', decided_at: null },
        agents: [agent({ status: 'not_evaluated', score: null, reason: 'consent_missing', trend: [], last_run_at: null })],
      }),
    );
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    expect(await screen.findByTestId('agent-monitoring-inactive')).toHaveTextContent('has not agreed');
    expect(screen.getByTestId('agent-monitoring-reason-41')).toHaveTextContent('has not agreed');
    expect(screen.getByTestId('agent-monitoring-score-41')).toHaveTextContent('–');
  });

  it('stops offering the picker at the limit', async () => {
    mock(overview({ watched_limit: 1 }));
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    await screen.findByTestId('agent-monitoring-row-41');
    expect(screen.getByTestId('agent-monitoring-add')).toBeDisabled();
    expect(screen.getByTestId('agent-monitoring-count')).toHaveTextContent('1 of 1');
  });

  it('shows the server refusal when a start is refused for the cap (another start got there first)', async () => {
    mock(overview({ agents: [] }));
    server.use(
      http.put(`${ROOT}/agents/:applicationId`, () =>
        HttpResponse.json({ error: 'monitoring.cap_reached', code: 'monitoring.cap_reached', message: 'full' }, { status: 409 }),
      ),
    );
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    await userEvent.click(await screen.findByTestId('agent-monitoring-add'));
    await userEvent.click(await screen.findByTestId('agent-monitoring-add-52'));
    expect(await screen.findByTestId('agent-monitoring-refusal')).toHaveTextContent('most agents it can');
  });

  it('asks first that the check uses model budget, sends nothing on Cancel, and follows the run after the 202', async () => {
    const runs: string[] = [];
    let running = false;
    server.use(
      http.get(ROOT, () => HttpResponse.json(overview({ agents: [agent({ last_run_status: running ? 'running' : 'finished' })] }))),
      http.post(`${ROOT}/agents/:applicationId/runs`, ({ params }) => {
        runs.push(String(params['applicationId']));
        running = true;
        return HttpResponse.json({ status: 'accepted' }, { status: 202 });
      }),
    );
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    await userEvent.click(await screen.findByTestId('agent-monitoring-run-41'));
    expect(await screen.findByTestId('agent-monitoring-run-dialog')).toHaveTextContent('uses this project\'s model budget');
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(runs).toEqual([]);
    await userEvent.click(screen.getByTestId('agent-monitoring-run-41'));
    await userEvent.click(await screen.findByRole('button', { name: 'Run now' }));
    await waitFor(() => expect(runs).toEqual(['41']));
    expect(await screen.findByTestId('agent-monitoring-run-result')).toHaveTextContent('was accepted');
  });

  it('shows the server refusal of a run in progress and of a run too soon, and offers an editor no run button', async () => {
    mock(overview());
    let code = 'monitoring.run_in_progress';
    server.use(
      http.post(`${ROOT}/agents/:applicationId/runs`, () =>
        HttpResponse.json({ error: code, code, message: 'no' }, { status: code === 'monitoring.run_too_soon' ? 429 : 409 }),
      ),
    );
    const { unmount } = renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    await userEvent.click(await screen.findByTestId('agent-monitoring-run-41'));
    await userEvent.click(await screen.findByRole('button', { name: 'Run now' }));
    expect(await screen.findByTestId('agent-monitoring-refusal')).toHaveTextContent('already has a run in progress');
    code = 'monitoring.run_too_soon';
    await userEvent.click(screen.getByTestId('agent-monitoring-run-41'));
    await userEvent.click(await screen.findByRole('button', { name: 'Run now' }));
    await waitFor(() => expect(screen.getByTestId('agent-monitoring-refusal')).toHaveTextContent('less than five minutes ago'));
    unmount();
    mock(overview({ can_manage: false, can_consent: false }));
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    await screen.findByTestId('agent-monitoring-row-41');
    expect(screen.queryByTestId('agent-monitoring-run-41')).toBeNull();
  });

  it('says that a Live check does not exercise the agent\'s tools, and leaves the note off a History-only list', async () => {
    mock(overview({ agents: [agent({ mode: 'live' })] }));
    const first = renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    expect(await screen.findByTestId('agent-monitoring-live-note')).toHaveTextContent('does not show that its tools');
    first.unmount();
    mock(overview());
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    await screen.findByTestId('agent-monitoring-row-41');
    expect(screen.queryByTestId('agent-monitoring-live-note')).toBeNull();
  });

  it('reports a failed read instead of an empty list', async () => {
    server.use(http.get(ROOT, () => HttpResponse.json({ error: 'x' }, { status: 500 })));
    renderWithQueryAndTheme(<MonitoringPanel projectId="7" />);
    expect(await screen.findByTestId('agent-monitoring-error')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-monitoring-empty')).toBeNull();
  });
});

function within41Mode(): HTMLElement {
  return screen.getByTestId('agent-monitoring-mode-41').parentElement!.querySelector('[role="combobox"]') as HTMLElement;
}

describe('MonitoringConsentCard', () => {
  it('sends the choice of a project admin', async () => {
    const record = mock(overview({ consent: { state: 'revoked', active: false, inactive_reason: 'consent_missing', decided_at: null } }));
    renderWithQueryAndTheme(<MonitoringConsentCard projectId="7" />);
    const input = (await screen.findByTestId('agent-monitoring-consent-switch')).querySelector('input') as HTMLInputElement;
    expect(input.checked).toBe(false);
    await userEvent.click(input);
    await waitFor(() => expect(record.consent).toEqual([{ granted: true }]));
  });

  it('shows a grant that the platform setting made void as off, and sends a new grant when it is turned on', async () => {
    const record = mock(overview({ consent: { state: 'granted', active: false, inactive_reason: 'consent_missing', decided_at: '2026-12-01T10:00:00Z' } }));
    renderWithQueryAndTheme(<MonitoringConsentCard projectId="7" />);
    const input = (await screen.findByTestId('agent-monitoring-consent-switch')).querySelector('input') as HTMLInputElement;
    expect(input.checked).toBe(false);
    await userEvent.click(input);
    await waitFor(() => expect(record.consent).toEqual([{ granted: true }]));
  });

  it('cannot be turned on while the platform setting is off, and is read-only for an editor', async () => {
    mock(overview({ platform_enabled: false, can_consent: false, consent: { state: 'none', active: false, inactive_reason: 'platform_disabled', decided_at: null } }));
    renderWithQueryAndTheme(<MonitoringConsentCard projectId="7" />);
    const input = (await screen.findByTestId('agent-monitoring-consent-switch')).querySelector('input') as HTMLInputElement;
    expect(input).toBeDisabled();
    expect(screen.getByTestId('agent-monitoring-consent-platform-off')).toBeInTheDocument();
  });
});
