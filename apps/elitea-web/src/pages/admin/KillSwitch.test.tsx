/**
 * Console › Kill switch (ADR-0041 decision 1): the active suspensions, Resume,
 * and Suspend with the platform stop behind the typed word STOP.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import type { ExecutionSuspensionRow } from '@/features/kill-switch';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { PLATFORM_STOP_CONFIRMATION, suspensionBody } from './AdminSuspendDialog';
import { AdminKillSwitch } from './KillSwitch';
import { confirmDangerousAction } from './__tests__/dangerousDialog';
import { renderAdminRoute } from './__tests__/testRouter';
import { findViewOnlyNotice, serveConsoleLevel } from './__tests__/viewOnly';

const ROW: ExecutionSuspensionRow = {
  id: '00000012-0000-4000-8001-000000000000',
  scope: 'agent',
  project_id: '00000007-0000-4000-8001-000000000000',
  application_id: '00000031-0000-4000-8001-000000000000',
  toolkit_type: null,
  reason: 'The agent sends repeated messages',
  actor_id: '00000004-0000-4000-8001-000000000000',
  source: 'manual',
  resume_requires: 'any_admin',
  created_at: '2026-10-28T09:15:02Z',
  cancelled_runs: 2,
  active: true,
  resumed_at: null,
  resumed_by: null,
  resume_reason: null,
};

const BREAKER_ROW: ExecutionSuspensionRow = {
  ...ROW,
  id: '00000014-0000-4000-8001-000000000000',
  actor_id: null,
  source: 'breaker',
  resume_requires: 'two_person',
  reason: 'Circuit breaker (error_rate): 11 of the last 20 runs failed (55 %).',
  breaker: { rule: 'error_rate', observed: 55, threshold: 50, unit: 'percent', tier: 'critical', window_runs: 20, failed_runs: 11 },
  resume_approved_by: null,
  resume_approved_at: null,
};

let rows: ExecutionSuspensionRow[];
let creates: unknown[];
let resumes: string[];

beforeEach(() => {
  rows = [ROW];
  creates = [];
  resumes = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/console/execution_suspensions', () => HttpResponse.json({ suspensions: rows })),
    http.post('*/console/execution_suspensions', async ({ request }) => {
      const body = (await request.json()) as Record<string, unknown>;
      creates.push(body);
      const created = { ...ROW, id: '00000013-0000-4000-8001-000000000000', scope: String(body['scope']), project_id: null, application_id: null };
      rows = [created, ...rows];
      return HttpResponse.json(created, { status: 201 });
    }),
    http.post('*/console/execution_suspensions/:id', ({ params }) => {
      const id = String(params['id']);
      resumes.push(id);
      if (id === '00000014-0000-4000-8001-000000000000:resume') {
        // A system two-person stop: the first approval is recorded (202).
        const approved = { ...BREAKER_ROW, resume_approved_by: '00000003-0000-4000-8001-000000000000', resume_approved_at: '2026-10-29T10:00:00Z' };
        rows = [approved];
        return HttpResponse.json(approved, { status: 202 });
      }
      if (id === '00000012-0000-4000-8001-000000000000:resume' && rows[0]?.resume_requires === 'two_person') {
        return HttpResponse.json({ error: 'no', code: 'resume_forbidden' }, { status: 403 });
      }
      rows = rows.filter((row) => `${row.id}:resume` !== id);
      return HttpResponse.json({ ...ROW, active: false });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

const G = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

describe('AdminKillSwitch', () => {
  it('lists the active suspensions and resumes one', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminKillSwitch refetchInterval={false} />);

    const row = await screen.findByTestId('kill-switch-row-00000012-0000-4000-8001-000000000000');
    expect(row).toHaveTextContent(`Project ${G(7)}, agent ${G(31)}`);
    expect(row).toHaveTextContent('Any administrator');
    await user.click(within(row).getByRole('button', { name: /^Resume:/ }));

    await waitFor(() => {
      expect(resumes).toEqual(['00000012-0000-4000-8001-000000000000:resume']);
    });
    expect(await screen.findByText('No suspension is active. Every run is admitted.')).toBeInTheDocument();
  });

  it('says why a resume is refused', async () => {
    rows = [{ ...ROW, resume_requires: 'two_person' }];
    const user = userEvent.setup();
    renderAdminRoute(<AdminKillSwitch refetchInterval={false} />);

    await user.click(within(await screen.findByTestId('kill-switch-row-00000012-0000-4000-8001-000000000000')).getByRole('button', { name: /^Resume:/ }));
    expect(await screen.findByText(/does not let you resume it/)).toBeInTheDocument();
  });

  it('shows the rule of a circuit breaker stop and records the first of two approvals', async () => {
    rows = [BREAKER_ROW];
    const user = userEvent.setup();
    renderAdminRoute(<AdminKillSwitch refetchInterval={false} />);

    const row = await screen.findByTestId('kill-switch-row-00000014-0000-4000-8001-000000000000');
    const reason = within(row).getByTestId('kill-switch-breaker-00000014-0000-4000-8001-000000000000');
    expect(reason).toHaveTextContent('Circuit breaker');
    expect(reason).toHaveTextContent('Error rate: 55 % (limit 50 %)');
    await user.click(within(row).getByRole('button', { name: /^Resume:/ }));

    expect(await screen.findByTestId('kill-switch-info')).toHaveTextContent(
      'A different platform administrator must resume this suspension',
    );
    expect(await screen.findByTestId('kill-switch-approved-00000014-0000-4000-8001-000000000000')).toHaveTextContent('Approved by user 00000003…');
  });
});

describe('suspensionBody', () => {
  const base = {
    projectId: '',
    applicationId: '',
    toolkitType: '',
    reason: 'incident',
    resumeRequires: 'two_person',
    confirm: '',
  };

  it('holds the platform stop until STOP is typed', () => {
    expect(suspensionBody({ ...base, scope: 'platform' })).toEqual({
      scope: 'platform',
      reason: 'incident',
      resume_requires: 'two_person',
      confirm: 'STOP',
    });
  });

  it('needs the key of each scope and a reason', () => {
    expect(suspensionBody({ ...base, scope: 'agent', projectId: '00000007-0000-4000-8001-000000000000' })).toBeUndefined();
    expect(suspensionBody({ ...base, scope: 'agent', projectId: '00000007-0000-4000-8001-000000000000', applicationId: '00000031-0000-4000-8001-000000000000' })).toMatchObject({
      project_id: '00000007-0000-4000-8001-000000000000',
      application_id: '00000031-0000-4000-8001-000000000000',
    });
    expect(suspensionBody({ ...base, scope: 'project', projectId: '-1' })).toBeUndefined();
    // An old number is not an id: nothing is sent.
    expect(suspensionBody({ ...base, scope: 'project', projectId: '7' })).toBeUndefined();
    expect(suspensionBody({ ...base, scope: 'project', projectId: '00000007-0000-4000-8001-000000000000' })).toMatchObject({
      project_id: '00000007-0000-4000-8001-000000000000',
    });
    expect(suspensionBody({ ...base, scope: 'project', projectId: 'abc' })).toBeUndefined();
    expect(suspensionBody({ ...base, scope: 'toolkit_type', toolkitType: ' GitHub ' })).toMatchObject({
      toolkit_type: 'github',
    });
    expect(suspensionBody({ ...base, scope: 'project', projectId: '00000007-0000-4000-8001-000000000000', reason: '  ' })).toBeUndefined();
  });

  it('says what each scope does to the runs in flight', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminKillSwitch refetchInterval={false} />);
    await screen.findByTestId('kill-switch-row-00000012-0000-4000-8001-000000000000');

    await user.click(screen.getByTestId('kill-switch-open'));
    expect(screen.getByTestId('kill-switch-effect')).toHaveTextContent('its runs in flight are cancelled');
    await user.click(screen.getByRole('combobox', { name: 'Scope' }));
    await user.click(await screen.findByRole('option', { name: 'Toolkit type' }));
    // A toolkit type suspension cancels nothing: the copy must not claim it does.
    const effect = screen.getByTestId('kill-switch-effect');
    expect(effect).toHaveTextContent('runs already in flight keep the toolkit until they end');
    expect(effect).not.toHaveTextContent('cancelled');
  });

  it('sends the platform stop through the dialog only after STOP', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminKillSwitch refetchInterval={false} />);
    await screen.findByTestId('kill-switch-row-00000012-0000-4000-8001-000000000000');

    await user.click(screen.getByTestId('kill-switch-open'));
    await user.click(screen.getByRole('combobox', { name: 'Scope' }));
    await user.click(await screen.findByRole('option', { name: 'Platform' }));
    await user.type(screen.getByRole('textbox', { name: 'Reason' }), 'incident');
    await user.click(screen.getByTestId('kill-switch-submit'));
    // Nothing is sent until the shared dialog has STOP and a reason code.
    expect(screen.getByTestId('admin-dangerous-confirm')).toBeDisabled();
    expect(creates).toEqual([]);
    await confirmDangerousAction(user, PLATFORM_STOP_CONFIRMATION, { text: '' });

    await waitFor(() => {
      expect(creates).toEqual([
        {
          scope: 'platform',
          reason: 'incident',
          resume_requires: 'any_admin',
          confirm: 'STOP',
          reason_code: 'incident',
        },
      ]);
    });
  });
});

// Read-only mode (R3.4b, issue 2613): at the read level of `kill-switch` the
// notice shows and every write is disabled, not hidden.
describe('view only', () => {
  it('disables the writes at the read level and keeps the listing', async () => {
    serveConsoleLevel('read', 'kill-switch');
    renderAdminRoute(<AdminKillSwitch refetchInterval={false} />);
    const row = await screen.findByTestId('kill-switch-row-00000012-0000-4000-8001-000000000000');
    await findViewOnlyNotice();
    await waitFor(() => expect(screen.getByTestId('kill-switch-open')).toBeDisabled());
    expect(within(row).getByRole('button', { name: /^Resume:/ })).toBeDisabled();
    // Showing the resumed suspensions is a read, and stays on.
    expect(screen.getByRole('switch', { name: 'Show resumed suspensions' })).toBeEnabled();
  });
});
