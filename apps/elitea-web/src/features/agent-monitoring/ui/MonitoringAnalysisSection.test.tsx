/**
 * Analyze with AI on real traffic (issue 4130): nothing is asked of the model
 * before the click, a finding names the turns it cites and opens one of them,
 * the proposed instructions are only saved by a second click and only as a
 * draft, and a refusal of the server is shown as a sentence.
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { MonitoringAnalysis } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';
import type { AgentId } from '@elitea/client-core/ids';

import { MonitoringAnalysisSection } from './MonitoringAnalysisSection';

const BASE = '/api/v2';
const PROJECT = '00000007-0000-4000-8001-000000000000';
const AGENT = '00000041-0000-4000-8001-000000000000' as AgentId;
const VERSION = '00000009-0000-4000-8001-000000000000';
const TURN = '00000031-0000-4000-8001-000000000000';
const ANALYZE = `${BASE}/projects/${PROJECT}/agent_monitoring/agents/${AGENT}/analyses`;
const LIFECYCLE = `${BASE}/elitea_core`;

function analysis(overrides: Partial<MonitoringAnalysis> = {}): MonitoringAnalysis {
  return {
    run_id: '00000002-0000-4000-8001-000000000000',
    version_id: VERSION,
    considered_turns: 10,
    used_turns: 6,
    summary: 'Refund questions are answered without an order number.',
    findings: [{ rank: 1, impact: 'high', title: 'No order number asked', detail: 'The agent promised a refund too early.', turns: [TURN] }],
    current_instructions: 'Help customers.\nBe brief.',
    instruction_fix: { rationale: 'Ask first.', instructions: 'Help customers.\nAlways ask for the order number.' },
    ...overrides,
  };
}

function mock(answer: () => Response | Promise<Response>, status = 'published'): { asked: number; versions: Record<string, unknown>[]; updates: Record<string, unknown>[]; published: number } {
  const seen = { asked: 0, versions: [] as Record<string, unknown>[], updates: [] as Record<string, unknown>[], published: 0 };
  server.use(
    http.post(ANALYZE, () => {
      seen.asked += 1;
      return answer();
    }),
    http.get(`${LIFECYCLE}/version/prompt_lib/:projectId/:applicationId/:versionId`, () =>
      HttpResponse.json({ id: VERSION, application_id: AGENT, name: 'v1', status, instructions: 'Help customers.\nBe brief.', agent_type: 'openai', llm_settings: { model_name: 'qwen' } }),
    ),
    http.post(`${LIFECYCLE}/versions/prompt_lib/:projectId/:applicationId`, async ({ request }) => {
      seen.versions.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ id: '0000000a-0000-4000-8001-000000000000', application_id: AGENT, name: 'x', status: 'draft' }, { status: 201 });
    }),
    http.put(`${LIFECYCLE}/version/prompt_lib/:projectId/:applicationId/:versionId`, async ({ request }) => {
      seen.updates.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ id: VERSION, application_id: AGENT, name: 'v1', status: 'draft' });
    }),
    http.post(`${LIFECYCLE}/publish/*`, () => {
      seen.published += 1;
      return HttpResponse.json({}, { status: 500 });
    }),
  );
  return seen;
}

const RUN = '00000002-0000-4000-8001-000000000000';

function render(onOpenTurn: (id: string) => void = () => undefined, onEvaluateVersion?: (id: string) => void, isLatest = true): void {
  renderWithQueryAndTheme(
    <MonitoringAnalysisSection projectId={PROJECT} applicationId={AGENT} runId={RUN} isLatest={isLatest} turns={[{ id: TURN, label: 'User 3' }]} onOpenTurn={onOpenTurn} onEvaluateVersion={onEvaluateVersion} />,
  );
}

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('MonitoringAnalysisSection', () => {
  it('sends the run it shows and offers the button only on the newest run', async () => {
    let body: unknown;
    mock(() => HttpResponse.json(analysis()));
    server.use(
      http.post(ANALYZE, async ({ request }) => {
        body = await request.json();
        return HttpResponse.json(analysis());
      }),
    );
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    await screen.findByTestId('agent-monitoring-analysis-summary');
    expect(body).toEqual({ run_id: RUN });
  });

  it('offers no button on a run that is not the newest, and says why', () => {
    mock(() => HttpResponse.json(analysis()));
    render(undefined, undefined, false);
    expect(screen.queryByTestId('agent-monitoring-analyze')).toBeNull();
    expect(screen.getByTestId('agent-monitoring-analysis-not-latest')).toHaveTextContent('Only the newest run');
  });

  it('refuses a new draft when the instructions changed since the analysis, and shows the new text', async () => {
    const seen = mock(() => HttpResponse.json(analysis()));
    server.use(
      http.get(`${LIFECYCLE}/version/prompt_lib/:projectId/:applicationId/:versionId`, () =>
        HttpResponse.json({ id: VERSION, application_id: AGENT, name: 'v1', status: 'published', instructions: 'Edited by someone else.', agent_type: 'openai' }),
      ),
    );
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    await userEvent.click(await screen.findByTestId('agent-monitoring-save-fix'));
    expect(await screen.findByTestId('agent-monitoring-fix-stale-text')).toHaveTextContent('Edited by someone else.');
    expect(seen.versions).toHaveLength(0);
  });

  it('sends the digest of the analysed text with an in-place save and shows the new text on a conflict', async () => {
    const draft = mock(() => HttpResponse.json(analysis()), 'draft');
    let sent: Record<string, unknown> = {};
    let reads = 0;
    server.use(
      http.get(`${LIFECYCLE}/version/prompt_lib/:projectId/:applicationId/:versionId`, () => {
        reads += 1;
        // The first read is the save's own base; later reads see the newer edit.
        const text = reads <= 2 ? 'Help customers.\nBe brief.' : 'Someone saved this meanwhile.';
        return HttpResponse.json({ id: VERSION, application_id: AGENT, name: 'v1', status: 'draft', instructions: text, agent_type: 'openai' });
      }),
      http.put(`${LIFECYCLE}/version/prompt_lib/:projectId/:applicationId/:versionId`, async ({ request }) => {
        sent = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({ error: 'version_instructions_changed' }, { status: 409 });
      }),
    );
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    const box = await screen.findByRole('checkbox');
    await waitFor(() => expect(box).toBeEnabled());
    await userEvent.click(box);
    await userEvent.click(screen.getByTestId('agent-monitoring-save-fix'));
    expect(await screen.findByTestId('agent-monitoring-fix-stale-text')).toHaveTextContent('Someone saved this meanwhile.');
    const expected = Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode('Help customers.\nBe brief.'))), (b) => b.toString(16).padStart(2, '0')).join('');
    expect(sent['expected_instructions_sha256']).toBe(expected);
    expect(draft.versions).toHaveLength(0);
  });

  it('asks nothing before the click, then shows findings that cite turns and opens one', async () => {
    const seen = mock(() => HttpResponse.json(analysis()));
    const open = vi.fn();
    render(open);
    expect(seen.asked).toBe(0);
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    expect(await screen.findByTestId('agent-monitoring-analysis-summary')).toHaveTextContent('without an order number');
    expect(screen.getByTestId('agent-monitoring-analysis')).toHaveTextContent('Based on the 6 lowest of 10 judged turns.');
    expect(screen.getByTestId('agent-monitoring-finding-1')).toHaveTextContent('High impact');
    await userEvent.click(screen.getByTestId(`agent-monitoring-cited-${TURN}`));
    expect(open).toHaveBeenCalledWith(TURN);
    expect(seen.asked).toBe(1);
  });

  it('saves the proposal only on the second click, as a draft, and never publishes', async () => {
    const seen = mock(() => HttpResponse.json(analysis()));
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    expect(await screen.findByTestId('agent-monitoring-fix-diff')).toHaveTextContent('Always ask for the order number.');
    expect(seen.versions).toHaveLength(0);
    await userEvent.click(screen.getByTestId('agent-monitoring-save-fix'));
    expect(await screen.findByTestId('agent-monitoring-fix-saved')).toHaveTextContent('not published');
    expect(seen.versions).toHaveLength(1);
    expect(seen.versions[0]).toMatchObject({ instructions: 'Help customers.\nAlways ask for the order number.', copy_tools_from_version_id: VERSION });
    expect(seen.versions[0]?.['name']).toMatch(/^analysis-fix-[a-z0-9]+$/);
    expect(seen.published).toBe(0);
  });

  it('offers Evaluate the new version only after the save and only with the permission, and starts nothing itself', async () => {
    mock(() => HttpResponse.json(analysis()));
    const evaluate = vi.fn();
    render(undefined, evaluate);
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    await screen.findByTestId('agent-monitoring-fix-diff');
    expect(screen.queryByTestId('agent-monitoring-evaluate-version')).toBeNull();
    await userEvent.click(screen.getByTestId('agent-monitoring-save-fix'));
    await userEvent.click(await screen.findByTestId('agent-monitoring-evaluate-version'));
    expect(evaluate).toHaveBeenCalledWith('0000000a-0000-4000-8001-000000000000');
  });

  it('hides Evaluate the new version without the permission to start a run', async () => {
    mock(() => HttpResponse.json(analysis()));
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    await userEvent.click(await screen.findByTestId('agent-monitoring-save-fix'));
    await screen.findByTestId('agent-monitoring-fix-saved');
    expect(screen.queryByTestId('agent-monitoring-evaluate-version')).toBeNull();
  });

  it('offers Update in place only for an unreleased draft, and a published version only gets a new draft', async () => {
    const published = mock(() => HttpResponse.json(analysis()), 'published');
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    expect(await screen.findByTestId('agent-monitoring-in-place-note')).toHaveTextContent('is not an unreleased draft');
    expect(screen.getByRole('checkbox')).toBeDisabled();
    await userEvent.click(screen.getByTestId('agent-monitoring-save-fix'));
    await screen.findByTestId('agent-monitoring-fix-saved');
    expect(published.versions).toHaveLength(1);
    expect(published.updates).toHaveLength(0);
  });

  it('rewrites the version itself when it is a draft and the person ticks Update in place', async () => {
    const draft = mock(() => HttpResponse.json(analysis()), 'draft');
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    const box = await screen.findByRole('checkbox');
    await waitFor(() => expect(box).toBeEnabled());
    await userEvent.click(box);
    await userEvent.click(screen.getByTestId('agent-monitoring-save-fix'));
    expect(await screen.findByTestId('agent-monitoring-fix-saved')).toHaveTextContent('was updated');
    expect(draft.updates).toHaveLength(1);
    expect(draft.updates[0]).toMatchObject({ instructions: 'Help customers.\nAlways ask for the order number.', name: 'v1' });
    expect(draft.versions).toHaveLength(0);
  });

  it('says why no fix is offered, and offers no save', async () => {
    mock(() => HttpResponse.json(analysis({ instruction_fix: null, instruction_fix_withheld: 'contains_personal_data' })));
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    expect(await screen.findByTestId('agent-monitoring-fix-withheld')).toHaveTextContent('looked personal');
    expect(screen.queryByTestId('agent-monitoring-save-fix')).toBeNull();
  });

  it('says a fix that adds a link is withheld, and why', async () => {
    mock(() => HttpResponse.json(analysis({ instruction_fix: null, instruction_fix_withheld: 'adds_link' })));
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    expect(await screen.findByTestId('agent-monitoring-fix-withheld')).toHaveTextContent('web address, e-mail address or domain');
  });

  it.each([
    [409, 'monitoring.analysis_no_run', 'no recent run'],
    [429, 'monitoring.analysis_cap_reached', 'used its analyses for today'],
    [409, 'monitoring.consent_missing', 'has not agreed'],
    [409, 'monitoring.analysis_run_not_latest', 'Only the newest run'],
    [409, 'monitoring.analysis_version_changed', 'instructions changed after this run'],
    [409, 'monitoring.analysis_version_gone', 'was deleted'],
    [429, 'monitoring.analysis_attempts_exhausted', 'Too many analyses failed'],
    [403, 'monitoring.analysis_version_forbidden', 'permission to read agent versions'],
  ])('shows the refusal %s %s as a sentence', async (status, code, text) => {
    mock(() => HttpResponse.json({ error: code, code, message: 'x' }, { status }));
    render();
    await userEvent.click(screen.getByTestId('agent-monitoring-analyze'));
    await waitFor(() => expect(screen.getByTestId('agent-monitoring-analysis-error')).toHaveTextContent(text));
    expect(screen.getByTestId('agent-monitoring-analyze')).toBeEnabled();
  });
});
