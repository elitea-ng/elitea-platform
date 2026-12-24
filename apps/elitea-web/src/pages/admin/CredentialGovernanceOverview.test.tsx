/** Admin › Agent registry › Overview: the runtime mode of credential governance (ADR-0039 Amendment 2, issue 4133). */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminCredentialGovernanceOverview } from './CredentialGovernanceOverview';
import { recordWrites, setField, signInAs } from './__tests__/agentGovernance';
import { renderAdminRoute } from './__tests__/testRouter';
import { serveConsoleLevel, serveConsoleLevelActions } from './__tests__/viewOnly';

const BASE = '*/admin/credential_governance';
const CHECKS = [
  { id: 'secret_store_ready', status: 'pass', blocking: true },
  { id: 'would_deny_recent', status: 'warning', blocking: false, count: 3 },
];

function state(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    mode: 'audit',
    stored: true,
    policy_revision_id: 'rev-1',
    version: 2,
    locked: false,
    ignored_environment: [],
    governed_runs_in_flight: 2,
    would_deny_recent: 3,
    ...over,
  };
}

function preflight(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    from_mode: 'audit',
    target_mode: 'enforce',
    blocked: false,
    checks: CHECKS,
    would_deny_count: 3,
    acknowledgement_required: true,
    generated_at: '2026-12-22T09:00:00Z',
    ...over,
  };
}

const PENDING = {
  id: 'chg-1',
  seq: 4,
  from_mode: 'audit',
  to_mode: 'enforce',
  to_revision_id: 'rev-1',
  note: 'Move the platform to Enforce today.',
  proposed_by: '12',
  source: 'console',
  state: 'pending',
  proposed_at: '2026-12-22T08:00:00Z',
  expires_at: '2026-12-23T08:00:00Z',
};

function serve(stateBody: Record<string, unknown>, pf: Record<string, unknown> = preflight()): void {
  server.use(
    http.get(BASE, () => HttpResponse.json(stateBody)),
    http.get(`${BASE}/preflight`, () => HttpResponse.json(pf)),
    http.get(`${BASE}/changes`, () =>
      HttpResponse.json({
        changes: [{ ...PENDING, state: 'applied', seq: 3, decided_at: '2026-12-21T10:00:00Z', confirmed_by: '40' }],
        total: 1,
        limit: 10,
        offset: 0,
      }),
    ),
    http.get(`${BASE}/would_deny`, () =>
      HttpResponse.json({
        would_deny: [
          {
            project_id: '00000007-0000-4000-8001-000000000000',
            application_version_id: '00000004-0000-4000-8001-000000000000',
            reasons: ['binding_not_active'],
            first_seen: '2026-12-20T00:00:00Z',
            last_seen: '2026-12-21T00:00:00Z',
            occurrences: 5,
          },
        ],
        total: 1,
        reason_count: { binding_not_active: 1 },
        limit: 10,
        offset: 0,
      }),
    ),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example/api/v2' });
  serveConsoleLevel('write', 'agent-registry');
  signInAs('99');
});

afterEach(() => {
  resetGeneratedClient();
  signInAs(undefined);
});

const G = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

describe('AdminCredentialGovernanceOverview', () => {
  it('shows the mode, the revision, the counts, the history and the would-deny events', async () => {
    serve(state());
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    expect(await screen.findByTestId('credential-governance-mode')).toHaveTextContent('Audit only');
    expect(screen.getByTestId('credential-governance-revision')).toHaveTextContent('rev-1');
    expect(screen.getByTestId('credential-governance-would-deny-recent')).toHaveTextContent('3');
    expect(await screen.findByTestId('credential-governance-history-row-chg-1')).toHaveTextContent(
      'Audit only to Enforce',
    );
    expect(await screen.findByText(`Version ${G(4)}, project ${G(7)}`)).toBeInTheDocument();
  }, 30_000);

  it('shows what Enforce would refuse before the person goes on, and asks for the count', async () => {
    serve(state());
    const writes = recordWrites(`${BASE}/changes`, { change: PENDING, preflight: preflight() });
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    await userEvent.click(await screen.findByTestId('credential-governance-change'));
    const dialog = await screen.findByTestId('credential-governance-change-dialog');
    setField('credential-governance-change-dialog-target', 'enforce');
    await userEvent.type(
      within(dialog).getByTestId('credential-governance-change-dialog-note'),
      'Move the platform to Enforce today.',
    );
    expect(await screen.findByTestId('credential-governance-preflight-would-refuse')).toHaveTextContent('3 groups');
    expect(await screen.findByTestId('credential-governance-preflight-reason-binding_not_active')).toBeInTheDocument();
    const next = within(dialog).getByRole('button', { name: 'Continue' });
    expect(next).toBeDisabled();
    await userEvent.type(screen.getByTestId('credential-governance-preflight-acknowledge'), '3');
    expect(next).toBeEnabled();
    expect(writes).toEqual([]);
  }, 30_000);

  it('does not let a change go on while a blocking check fails', async () => {
    serve(
      state(),
      preflight({
        blocked: true,
        acknowledgement_required: false,
        checks: [{ id: 'secret_store_ready', status: 'fail', blocking: true }],
      }),
    );
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    await userEvent.click(await screen.findByTestId('credential-governance-change'));
    const dialog = await screen.findByTestId('credential-governance-change-dialog');
    setField('credential-governance-change-dialog-target', 'enforce');
    await userEvent.type(
      within(dialog).getByTestId('credential-governance-change-dialog-note'),
      'Move the platform to Enforce today.',
    );
    expect(await screen.findByTestId('credential-governance-preflight-blocked')).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Continue' })).toBeDisabled();
  }, 30_000);

  it('gives the proposer no Confirm or Decline, only Cancel', async () => {
    serve(state({ pending: PENDING }));
    signInAs('12');
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    expect(await screen.findByTestId('credential-governance-pending-confirm')).toBeDisabled();
    expect(screen.getByTestId('credential-governance-pending-decline')).toBeDisabled();
    expect(screen.getByTestId('credential-governance-pending-cancel')).toBeEnabled();
  }, 30_000);

  it('gives a different person Confirm and Decline, and no Cancel', async () => {
    serve(state({ pending: PENDING }));
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    expect(await screen.findByTestId('credential-governance-pending-confirm')).toBeEnabled();
    expect(screen.getByTestId('credential-governance-pending-decline')).toBeEnabled();
    expect(screen.getByTestId('credential-governance-pending-cancel')).toBeDisabled();
  }, 30_000);

  it('says when the deployment fixes the mode', async () => {
    serve(state({ locked: true }));
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    expect(await screen.findByTestId('credential-governance-change')).toBeDisabled();
    expect(screen.getByTestId('credential-governance-change-blocked')).toHaveTextContent('fixes the mode');
  }, 30_000);

  it('lets nobody confirm a waiting change while the deployment fixes the mode, and still lets it end', async () => {
    serve(state({ locked: true, pending: PENDING }));
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    expect(await screen.findByTestId('credential-governance-pending-confirm')).toBeDisabled();
    expect(screen.getByTestId('credential-governance-pending-reasons')).toHaveTextContent('fixes the mode');
    expect(screen.getByTestId('credential-governance-pending-decline')).toBeEnabled();
  }, 30_000);

  it('gives a person without the propose permission no Change the mode, with the reason', async () => {
    serveConsoleLevelActions('write', ['agent-registry'], ['credential_governance_mode_approve']);
    serve(state());
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    expect(await screen.findByTestId('credential-governance-change-blocked')).toHaveTextContent('do not let you propose');
    expect(screen.getByTestId('credential-governance-change')).toBeDisabled();
  }, 30_000);

  it('gives a person without the approve permission no Confirm and no Decline, with the reason', async () => {
    serveConsoleLevelActions('write', ['agent-registry'], ['credential_governance_mode_manage']);
    serve(state({ pending: PENDING }));
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    await waitFor(() =>
      expect(screen.getByTestId('credential-governance-pending-reasons')).toHaveTextContent('do not let you confirm'),
    );
    expect(screen.getByTestId('credential-governance-pending-confirm')).toBeDisabled();
    expect(screen.getByTestId('credential-governance-pending-decline')).toBeDisabled();
  }, 30_000);

  it('lets an approver who only reads the registry confirm: the item does not carry the permission', async () => {
    serveConsoleLevelActions('read', ['agent-registry'], ['credential_governance_mode_approve']);
    serve(state({ pending: PENDING }));
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    expect(await screen.findByTestId('credential-governance-change')).toBeDisabled();
    expect(screen.getByTestId('credential-governance-pending-confirm')).toBeEnabled();
    expect(screen.getByTestId('credential-governance-pending-decline')).toBeEnabled();
  }, 30_000);

  it('says when credential governance is not switched on', async () => {
    server.use(http.get(BASE, () => new HttpResponse(null, { status: 404 })));
    renderAdminRoute(<AdminCredentialGovernanceOverview />);
    expect(await screen.findByTestId('credential-governance-failure')).toHaveTextContent('not switched on');
    expect(screen.queryByTestId('credential-governance-mode')).toBeNull();
  }, 30_000);
});
