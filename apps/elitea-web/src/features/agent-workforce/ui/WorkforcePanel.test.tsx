import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { scorecard, workforceAgent, workforceProposal } from '../__tests__/fixtures';
import { WorkforcePanel } from './WorkforcePanel';

const BASE = '/api/v2';
const ROOT = `${BASE}/elitea_core/agent_workforce/prompt_lib/:projectId`;

function mock(agent = workforceAgent({ scorecard: scorecard() }), proposals = [workforceProposal()]): void {
  server.use(
    http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '00000004-0000-4000-8001-000000000000', name: 'Ann' })),
    http.get(`${ROOT}/agents/:applicationId`, () => HttpResponse.json(agent)),
    http.get(`${ROOT}/agents/:applicationId/scorecards`, () => HttpResponse.json({ rows: [scorecard()], total: 1 })),
    http.get(`${ROOT}/agents/:applicationId/impact`, () =>
      HttpResponse.json({
        conversations: 3,
        conversations_led: 1,
        teams: [],
        nested_by: [{ application_id: '00000030-0000-4000-8001-000000000000', name: 'Router' }],
        schedules: 1,
        triggers: 0,
        published_versions: 2,
        suspension: null,
        legal_hold: false,
        lifecycle_state: 'active',
      }),
    ),
    http.get(`${ROOT}/proposals`, () => HttpResponse.json({ rows: proposals, total: proposals.length })),
  );
}

const parentOf = (element: Element): Element => element.parentElement as Element;
/** The text field around its input: the input stands in its frame, the frame in the field. */
const fieldOf = (input: Element): Element => parentOf(parentOf(input));

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('WorkforcePanel', () => {
  it('asks to save the agent first', () => {
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={undefined} />);
    expect(screen.getByTestId('agent-workforce-unsaved')).toBeInTheDocument();
  });

  it('shows the state, the scorecard and the proposals', async () => {
    mock();
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-workforce-state')).toHaveTextContent('Active');
    expect(screen.getByTestId('agent-workforce-scorecard')).toHaveTextContent('25%');
    expect(await screen.findByTestId('agent-workforce-proposal-00000007-0000-4000-8001-000000000000')).toHaveTextContent('reviewer agent');
  });

  it('names the rule of a notice the workforce policy raised', async () => {
    mock(workforceAgent({ scorecard: scorecard() }), [
      workforceProposal({ source: 'policy', policy_rule: 'unused', proposer_application_id: null, execution_id: null }),
    ]);
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-workforce-proposal-00000007-0000-4000-8001-000000000000')).toHaveTextContent('workforce policy (rule unused)');
  });

  it('shows a viewer the state only: no scorecard, no proposals, no reads of them', async () => {
    const reads: string[] = [];
    mock(workforceAgent({ can_manage: false, is_owner: false, scorecard: null }));
    server.use(
      http.get(`${ROOT}/agents/:applicationId/scorecards`, () => {
        reads.push('scorecards');
        return HttpResponse.json({ code: 'workforce_forbidden' }, { status: 403 });
      }),
      http.get(`${ROOT}/proposals`, () => {
        reads.push('proposals');
        return HttpResponse.json({ code: 'workforce_forbidden' }, { status: 403 });
      }),
    );
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-workforce-state')).toHaveTextContent('Active');
    expect(screen.queryByTestId('agent-workforce-scorecard')).toBeNull();
    expect(screen.queryByTestId('agent-workforce-no-scorecard')).toBeNull();
    expect(screen.queryByTestId('agent-workforce-propose')).toBeNull();
    expect(reads).toEqual([]);
  });

  it('approving a retirement previews the impact and confirms the nesting', async () => {
    let body: unknown;
    mock();
    server.use(
      http.post(`${ROOT}/proposals/:proposalId/approve`, async ({ request }) => {
        body = await request.json();
        return HttpResponse.json(workforceProposal({ status: 'approved' }));
      }),
    );
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-workforce-approve-00000007-0000-4000-8001-000000000000'));
    expect(await screen.findByTestId('agent-workforce-impact-nested')).toHaveTextContent('Router');
    await userEvent.click(screen.getByTestId('agent-workforce-confirm-nested'));
    await userEvent.click(screen.getByRole('button', { name: 'Approve' }));
    await waitFor(() => expect(body).toEqual({ confirm_nested: true }));
  });

  it('badges an automatically hired agent on probation, until a manager keeps it', async () => {
    mock(workforceAgent({ auto_hired_at: '2026-11-10T00:00:00Z', probation_until: '2026-11-24T00:00:00Z' }), []);
    const first = renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    expect(await screen.findByText(/On probation until/)).toBeInTheDocument();
    first.unmount();
    mock(workforceAgent({ auto_hired_at: '2026-11-10T00:00:00Z', probation_until: '2026-11-24T00:00:00Z', probation_reviewed_at: '2026-11-12T00:00:00Z' }), []);
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    await screen.findByTestId('agent-workforce-state');
    expect(screen.queryByText(/On probation until/)).toBeNull();
  });

  it('a manager reinstates a retired agent', async () => {
    let called = false;
    mock(workforceAgent({ lifecycle_state: 'retired', reinstate_until: '2099-01-01T00:00:00Z' }), []);
    server.use(
      http.post(`${ROOT}/agents/:applicationId/reinstate`, () => {
        called = true;
        return HttpResponse.json(workforceAgent());
      }),
    );
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    expect(await screen.findByTestId('agent-workforce-state')).toHaveTextContent('Retired');
    await userEvent.click(screen.getByTestId('agent-workforce-reinstate'));
    await waitFor(() => expect(called).toBe(true));
  });

  it('shows the server refusal of a proposal', async () => {
    mock(workforceAgent(), []);
    server.use(
      http.post(`${ROOT}/proposals`, () =>
        HttpResponse.json({ error: 'workforce_guard_refused', code: 'workforce_guard_refused', message: 'A critical-tier agent is exempt.' }, { status: 403 }),
      ),
    );
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-workforce-propose'));
    await userEvent.type(screen.getByTestId('agent-workforce-propose-rationale'), 'Unused for months');
    await userEvent.click(screen.getByRole('button', { name: 'Propose' }));
    expect(await screen.findByTestId('agent-workforce-propose-error')).toHaveTextContent('critical-tier');
  });

  it('spaces the panel, the scorecard and a proposal on the spacing scale', async () => {
    mock();
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    const row = getComputedStyle(await screen.findByTestId('agent-workforce-proposal-00000007-0000-4000-8001-000000000000'));
    expect([row.gap, row.paddingTop, row.paddingBottom]).toEqual([spacingStep(0.5), spacingStep(1), spacingStep(1)]);
    expect(getComputedStyle(parentOf(screen.getByTestId('agent-workforce-approve-00000007-0000-4000-8001-000000000000'))).gap).toBe(spacingStep(1));
    expect(getComputedStyle(screen.getByTestId('agent-workforce-panel')).gap).toBe(spacingStep(2));
    expect(getComputedStyle(parentOf(screen.getByTestId('agent-workforce-state'))).gap).toBe(spacingStep(1.5));
    const card = getComputedStyle(screen.getByTestId('agent-workforce-scorecard'));
    expect([card.columnGap, card.rowGap]).toEqual([spacingStep(2), spacingStep(0.5)]);
  });

  it('spaces the approve dialog and its impact preview on the spacing scale', async () => {
    mock();
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-workforce-approve-00000007-0000-4000-8001-000000000000'));
    const impact = await screen.findByTestId('agent-workforce-impact');
    expect(getComputedStyle(impact).gap).toBe(spacingStep(0.5));
    expect(getComputedStyle(parentOf(impact)).gap).toBe(spacingStep(1));
  });

  it('spaces the dialog of the owner and the dialog of a new proposal on the spacing scale', async () => {
    mock(workforceAgent({ is_owner: true }), [workforceProposal({ status: 'asked_owner' })]);
    renderWithQueryAndTheme(<WorkforcePanel projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000041-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('agent-workforce-comment-00000007-0000-4000-8001-000000000000'));
    expect(getComputedStyle(parentOf(fieldOf(await screen.findByTestId('agent-workforce-text')))).gap).toBe(spacingStep(1));
    await userEvent.keyboard('{Escape}');
    await userEvent.click(screen.getByTestId('agent-workforce-propose'));
    expect(getComputedStyle(parentOf(fieldOf(await screen.findByTestId('agent-workforce-propose-rationale')))).gap).toBe(spacingStep(1.5));
  });
});
