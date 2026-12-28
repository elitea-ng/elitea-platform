/**
 * Settings › Monitoring (issue 4129): an editor reads and is offered nothing
 * to change, a project admin manages the list, opens a run, the page says why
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

import { MonitoringChatNotice } from './MonitoringChatNotice';
import { MonitoringConsentCard } from './MonitoringConsentCard';
import { MonitoringPanel } from './MonitoringPanel';

const BASE = '/api/v2';
const ROOT = `${BASE}/projects/:projectId/agent_monitoring`;

function agent(overrides: Partial<MonitoringAgent> = {}): MonitoringAgent {
  return {
    application_id: '00000041-0000-4000-8001-000000000000',
    name: 'Triage',
    mode: 'history',
    status: 'passed',
    score: 84.4,
    trend: [
      { run_id: '00000001-0000-4000-8001-000000000000', mode: 'history', score: 80, finished_at: '2026-12-01T10:00:00Z' },
      { run_id: '00000002-0000-4000-8001-000000000000', mode: 'history', score: 84.4, finished_at: '2026-12-02T10:00:00Z' },
    ],
    last_run_id: '00000002-0000-4000-8001-000000000000',
    last_run_mode: 'history',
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
      HttpResponse.json({ rows: [{ id: '00000034-0000-4000-8001-000000000000', name: 'Writer', project_id: '00000007-0000-4000-8001-000000000000' }], total: 1 }),
    ),
    http.put(`${ROOT}/agents/:applicationId`, async ({ request, params }) => {
      record.watched.push({ id: params['applicationId'], ...((await request.json()) as object) });
      return HttpResponse.json(agent({ application_id: String(params['applicationId']) }));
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
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-monitoring-row-00000041-0000-4000-8001-000000000000')).toBeInTheDocument();
    expect(screen.getByTestId('agent-monitoring-readonly')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-monitoring-manage')).toBeNull();
    expect(screen.queryByTestId('agent-monitoring-mode-00000041-0000-4000-8001-000000000000')).toBeNull();
    expect(screen.getByTestId('agent-monitoring-score-00000041-0000-4000-8001-000000000000')).toHaveTextContent('84');
    expect(screen.getByTestId('agent-monitoring-trend-00000041-0000-4000-8001-000000000000')).toHaveTextContent('80, 84');
    expect(screen.getByTestId('agent-monitoring-change-00000041-0000-4000-8001-000000000000')).toHaveTextContent('+4 vs previous History run');
    expect(screen.getByTestId('agent-monitoring-last-00000041-0000-4000-8001-000000000000')).toHaveTextContent('History · 12 turns');
    await userEvent.click(screen.getByTestId('agent-monitoring-menu-00000041-0000-4000-8001-000000000000'));
    expect(await screen.findByTestId('agent-monitoring-open-run-00000041-0000-4000-8001-000000000000')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-monitoring-remove-00000041-0000-4000-8001-000000000000')).toBeNull();
  });

  it('lets an admin change the mode and remove, and sends exactly that', async () => {
    const record = mock(overview());
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await screen.findByTestId('agent-monitoring-row-00000041-0000-4000-8001-000000000000');
    await userEvent.click(screen.getByTestId('agent-monitoring-menu-00000041-0000-4000-8001-000000000000'));
    await userEvent.click(await screen.findByTestId('agent-monitoring-remove-00000041-0000-4000-8001-000000000000'));
    await waitFor(() => expect(record.removed).toEqual(['00000041-0000-4000-8001-000000000000']));
    await userEvent.click(within41Mode());
    await userEvent.click(await screen.findByRole('option', { name: 'Hybrid' }));
    await waitFor(() => expect(record.watched).toEqual([{ id: '00000041-0000-4000-8001-000000000000', mode: 'hybrid' }]));
  });

  it('saves the ticked agents: adds in Live mode, removes the unticked', async () => {
    const record = mock(overview());
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-monitoring-manage'));
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Writer' }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Triage' }));
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(record.watched).toEqual([{ id: '00000034-0000-4000-8001-000000000000', mode: 'live' }]));
    expect(record.removed).toEqual(['00000041-0000-4000-8001-000000000000']);
    await waitFor(() => expect(screen.queryByTestId('agent-monitoring-manage-dialog')).toBeNull());
  });

  it('counts the agents by status and gives the reason of a failed and a warning one', async () => {
    mock(
      overview({
        agents: [agent(), agent({ application_id: '00000042-0000-4000-8001-000000000000', status: 'failed' }), agent({ application_id: '00000043-0000-4000-8001-000000000000', status: 'warning', fallback: 'live', reason: 'history_too_thin' })],
      }),
    );
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-monitoring-tile-monitored')).toHaveTextContent('Monitored3');
    expect(screen.getByTestId('agent-monitoring-tile-failed')).toHaveTextContent('Failed1');
    expect(screen.getByTestId('agent-monitoring-tile-not_evaluated')).toHaveTextContent('Not evaluated0');
    expect(screen.getByTestId('agent-monitoring-reason-00000042-0000-4000-8001-000000000000')).toHaveTextContent('misses its target');
    expect(screen.getByTestId('agent-monitoring-reason-00000043-0000-4000-8001-000000000000')).toHaveTextContent('fell by 10 points');
    expect(screen.getByTestId('agent-monitoring-fallback-00000043-0000-4000-8001-000000000000')).toHaveTextContent('Live health check: Not enough chat turns');
    expect(screen.queryByTestId('agent-monitoring-reason-00000041-0000-4000-8001-000000000000')).toBeNull();
  });

  it('opens the last run as figures, and a turn only for a person who may read it', async () => {
    let reads = 0;
    mock(overview());
    server.use(
      http.get(`${ROOT}/agents/:applicationId/runs/:runId`, () =>
        HttpResponse.json({
          id: '00000002-0000-4000-8001-000000000000', mode: 'history', trigger: 'scheduled', status: 'finished', outcome: 'passed', headline: 84.4, judged_turns: 2, sampled_turns: 2,
          finished_at: '2026-12-02T10:00:00Z', created_at: '2026-12-02T09:59:00Z',
          turns: [
            { id: '00000031-0000-4000-8001-000000000000', label: 'User 1', status: 'ok', score: 84.4, dimension_scores: {}, has_text: true },
            { id: '00000032-0000-4000-8001-000000000000', label: 'User 2', status: 'error', score: null, dimension_scores: {}, has_text: false },
          ],
        }),
      ),
      http.get(`${ROOT}/agents/:applicationId/runs/:runId/turns/:turnId`, () => {
        reads += 1;
        return HttpResponse.json({ id: '00000031-0000-4000-8001-000000000000', run_id: '00000002-0000-4000-8001-000000000000', rationale: 'On topic.' });
      }),
    );
    const open = async (): Promise<void> => {
      await userEvent.click(await screen.findByTestId('agent-monitoring-menu-00000041-0000-4000-8001-000000000000'));
      await userEvent.click(await screen.findByTestId('agent-monitoring-open-run-00000041-0000-4000-8001-000000000000'));
      expect(await screen.findByTestId('agent-monitoring-turn-00000031-0000-4000-8001-000000000000')).toHaveTextContent('84 of 100');
    };
    const editor = renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await open();
    expect(screen.queryByTestId('agent-monitoring-read-turn-00000031-0000-4000-8001-000000000000')).toBeNull();
    editor.unmount();

    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} canReadTurns />);
    await open();
    expect(screen.queryByTestId('agent-monitoring-read-turn-00000032-0000-4000-8001-000000000000')).toBeNull();
    // Each opening is audited, so nothing is read before the button.
    expect(reads).toBe(0);
    await userEvent.click(screen.getByTestId('agent-monitoring-read-turn-00000031-0000-4000-8001-000000000000'));
    expect(await screen.findByTestId('agent-monitoring-reading')).toHaveTextContent('On topic.');
    expect(reads).toBe(1);
    // Analyze with AI is offered with the same permission, and not before it is pressed.
    expect(screen.getByTestId('agent-monitoring-analysis')).toBeInTheDocument();
  });

  it('offers no Analyze with AI to a person who may not read turns', async () => {
    mock(overview());
    server.use(
      http.get(`${ROOT}/agents/:applicationId/runs/:runId`, () =>
        HttpResponse.json({
          id: '00000002-0000-4000-8001-000000000000', mode: 'history', trigger: 'scheduled', status: 'finished', outcome: 'passed', headline: 84.4, judged_turns: 1, sampled_turns: 1,
          finished_at: '2026-12-02T10:00:00Z', created_at: '2026-12-02T09:59:00Z',
          turns: [{ id: '00000031-0000-4000-8001-000000000000', label: 'User 1', status: 'ok', score: 84.4, dimension_scores: {}, has_text: true }],
        }),
      ),
    );
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-monitoring-menu-00000041-0000-4000-8001-000000000000'));
    await userEvent.click(await screen.findByTestId('agent-monitoring-open-run-00000041-0000-4000-8001-000000000000'));
    await screen.findByTestId('agent-monitoring-turn-00000031-0000-4000-8001-000000000000');
    expect(screen.queryByTestId('agent-monitoring-analysis')).toBeNull();
  });

  it('says why nothing is evaluated when the consent is not active', async () => {
    mock(
      overview({
        consent: { state: 'none', active: false, inactive_reason: 'consent_missing', decided_at: null },
        agents: [agent({ status: 'not_evaluated', score: null, reason: 'consent_missing', trend: [], last_run_at: null })],
      }),
    );
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-monitoring-inactive')).toHaveTextContent('has not agreed');
    expect(screen.getByTestId('agent-monitoring-reason-00000041-0000-4000-8001-000000000000')).toHaveTextContent('has not agreed');
    expect(screen.getByTestId('agent-monitoring-score-00000041-0000-4000-8001-000000000000')).toHaveTextContent('–');
  });

  it('refuses more agents than the limit and says how many to untick', async () => {
    mock(overview({ watched_limit: 1 }));
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-monitoring-count')).toHaveTextContent('1 of 1');
    await userEvent.click(screen.getByTestId('agent-monitoring-manage'));
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Writer' }));
    expect(screen.getByTestId('agent-monitoring-manage-over')).toHaveTextContent('at most 1 agents. Untick 1 to save.');
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
  });

  it('shows the server refusal when a start is refused for the cap (another start got there first)', async () => {
    mock(overview({ agents: [] }));
    server.use(
      http.put(`${ROOT}/agents/:applicationId`, () =>
        HttpResponse.json({ error: 'monitoring.cap_reached', code: 'monitoring.cap_reached', message: 'full' }, { status: 409 }),
      ),
    );
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-monitoring-manage'));
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Writer' }));
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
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
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-monitoring-run-00000041-0000-4000-8001-000000000000'));
    expect(await screen.findByTestId('agent-monitoring-run-dialog')).toHaveTextContent('uses this project\'s model budget');
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(runs).toEqual([]);
    await userEvent.click(screen.getByTestId('agent-monitoring-run-00000041-0000-4000-8001-000000000000'));
    await userEvent.click(await screen.findByRole('button', { name: 'Run now' }));
    await waitFor(() => expect(runs).toEqual(['00000041-0000-4000-8001-000000000000']));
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
    const { unmount } = renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-monitoring-run-00000041-0000-4000-8001-000000000000'));
    await userEvent.click(await screen.findByRole('button', { name: 'Run now' }));
    expect(await screen.findByTestId('agent-monitoring-refusal')).toHaveTextContent('already has a run in progress');
    code = 'monitoring.run_too_soon';
    await userEvent.click(screen.getByTestId('agent-monitoring-run-00000041-0000-4000-8001-000000000000'));
    await userEvent.click(await screen.findByRole('button', { name: 'Run now' }));
    await waitFor(() => expect(screen.getByTestId('agent-monitoring-refusal')).toHaveTextContent('less than five minutes ago'));
    unmount();
    mock(overview({ can_manage: false, can_consent: false }));
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await screen.findByTestId('agent-monitoring-row-00000041-0000-4000-8001-000000000000');
    expect(screen.queryByTestId('agent-monitoring-run-00000041-0000-4000-8001-000000000000')).toBeNull();
  });

  it('says that a Live check does not exercise the agent\'s tools, and leaves the note off a History-only list', async () => {
    mock(overview({ agents: [agent({ mode: 'live' })] }));
    const first = renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-monitoring-live-note')).toHaveTextContent('does not show that its tools');
    first.unmount();
    mock(overview());
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    await screen.findByTestId('agent-monitoring-row-00000041-0000-4000-8001-000000000000');
    expect(screen.queryByTestId('agent-monitoring-live-note')).toBeNull();
  });

  it('reports a failed read instead of an empty list', async () => {
    server.use(http.get(ROOT, () => HttpResponse.json({ error: 'x' }, { status: 500 })));
    renderWithQueryAndTheme(<MonitoringPanel projectId={'00000007-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-monitoring-error')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-monitoring-empty')).toBeNull();
  });
});

function within41Mode(): HTMLElement {
  return screen.getByTestId('agent-monitoring-mode-00000041-0000-4000-8001-000000000000').parentElement!.querySelector('[role="combobox"]') as HTMLElement;
}

describe('MonitoringConsentCard', () => {
  it('sends the choice of a project admin', async () => {
    const record = mock(overview({ consent: { state: 'revoked', active: false, inactive_reason: 'consent_missing', decided_at: null } }));
    renderWithQueryAndTheme(<MonitoringConsentCard projectId={'00000007-0000-4000-8001-000000000000'} />);
    const input = (await screen.findByTestId('agent-monitoring-consent-switch')).querySelector('input') as HTMLInputElement;
    expect(input.checked).toBe(false);
    await userEvent.click(input);
    await waitFor(() => expect(record.consent).toEqual([{ granted: true }]));
  });

  it('shows a grant that the platform setting made void as off, and sends a new grant when it is turned on', async () => {
    const record = mock(overview({ consent: { state: 'granted', active: false, inactive_reason: 'consent_missing', decided_at: '2026-12-01T10:00:00Z' } }));
    renderWithQueryAndTheme(<MonitoringConsentCard projectId={'00000007-0000-4000-8001-000000000000'} />);
    const input = (await screen.findByTestId('agent-monitoring-consent-switch')).querySelector('input') as HTMLInputElement;
    expect(input.checked).toBe(false);
    await userEvent.click(input);
    await waitFor(() => expect(record.consent).toEqual([{ granted: true }]));
  });

  it('shows and removes the chat notice as soon as the agreement is given and withdrawn', async () => {
    let active = false;
    const consent = () => ({ state: active ? 'granted' : 'revoked', active, decided_at: null }) as const;
    server.use(
      http.get(ROOT, () => HttpResponse.json(overview({ consent: consent() }))),
      http.get(`${ROOT}/notice`, () => HttpResponse.json({ chat_history_scored: active })),
      http.put(`${ROOT}/consent`, async ({ request }) => {
        active = ((await request.json()) as { granted: boolean }).granted;
        return HttpResponse.json({ platform_enabled: true, consent: consent() });
      }),
    );
    renderWithQueryAndTheme(
      <>
        <MonitoringConsentCard projectId={'00000007-0000-4000-8001-000000000000'} />
        <MonitoringChatNotice projectId={'00000007-0000-4000-8001-000000000000'} />
      </>,
    );
    const toggle = (await screen.findByTestId('agent-monitoring-consent-switch')).querySelector('input') as HTMLInputElement;
    expect(screen.queryByTestId('chat-monitoring-notice')).toBeNull();
    await userEvent.click(toggle);
    expect(await screen.findByTestId('chat-monitoring-notice')).toBeInTheDocument();
    await waitFor(() => expect(toggle).toBeEnabled());
    await userEvent.click(toggle);
    await waitFor(() => expect(screen.queryByTestId('chat-monitoring-notice')).toBeNull());
  });

  it('cannot be turned on while the platform setting is off, and is read-only for an editor', async () => {
    mock(overview({ platform_enabled: false, can_consent: false, consent: { state: 'none', active: false, inactive_reason: 'platform_disabled', decided_at: null } }));
    renderWithQueryAndTheme(<MonitoringConsentCard projectId={'00000007-0000-4000-8001-000000000000'} />);
    const input = (await screen.findByTestId('agent-monitoring-consent-switch')).querySelector('input') as HTMLInputElement;
    expect(input).toBeDisabled();
    expect(screen.getByTestId('agent-monitoring-consent-platform-off')).toBeInTheDocument();
  });
});

describe('the chat notice', () => {
  const line = /may score agent answers from chat history/;

  it('tells the people in the chat while the agreement is in force', async () => {
    server.use(http.get(`${ROOT}/notice`, () => HttpResponse.json({ chat_history_scored: true })));
    renderWithQueryAndTheme(<MonitoringChatNotice projectId={'00000007-0000-4000-8001-000000000000'} />);
    expect(await screen.findByText(line)).toBeInTheDocument();
  });

  it.each([
    ['nothing is scored', () => HttpResponse.json({ chat_history_scored: false })],
    ['the read is refused', () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })],
  ])('shows nothing when %s', async (_name, answer) => {
    let asked = 0;
    server.use(
      http.get(`${ROOT}/notice`, () => {
        asked += 1;
        return answer();
      }),
    );
    renderWithQueryAndTheme(<MonitoringChatNotice projectId={'00000007-0000-4000-8001-000000000000'} />);
    await waitFor(() => expect(asked).toBe(1));
    expect(screen.queryByTestId('chat-monitoring-notice')).toBeNull();
  });
});
