/**
 * Rendering and behaviour tests for `pages/admin/Retention.tsx` (issue 1495).
 *
 * The page writes data-destruction policy and legal holds, so each write test
 * asserts the REQUEST the control produced, not only what the screen shows.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import type { LegalHold, RetentionPolicy } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminRetention } from './Retention';
import { confirmDangerousAction } from './__tests__/dangerousDialog';
import { renderAdminRoute } from './__tests__/testRouter';
import {
  enabledWriteControls,
  findViewOnlyNotice,
  serveConsoleLevel,
  serveConsoleLevelActions,
} from './__tests__/viewOnly';

interface RecordedRequest {
  readonly method: string;
  readonly url: string;
  readonly body: unknown;
}

let recorded: RecordedRequest[] = [];

function policy(overrides: Partial<RetentionPolicy> & { data_class: string }): RetentionPolicy {
  return {
    project_id: null,
    min_age_days: 0,
    max_age_days: null,
    allow_project_override: false,
    overrides_supported: false,
    floor_days: 1,
    enforced_by: `${overrides.data_class} sweep`,
    updated_by: null,
    updated_at: '2026-10-28T00:00:00Z',
    ...overrides,
  };
}

const POLICIES: RetentionPolicy[] = [
  policy({ data_class: 'conversation', allow_project_override: true, overrides_supported: true }),
  policy({ data_class: 'gateway_request_log', min_age_days: 1, max_age_days: 92 }),
  policy({ data_class: 'admin_audit', min_age_days: 7, max_age_days: 365, floor_days: 7 }),
  policy({
    data_class: 'conversation',
    project_id: '00000004-0000-4000-8001-000000000000',
    max_age_days: 30,
    overrides_supported: true,
  }),
];

const HOLD: LegalHold = {
  id: '00000011-0000-4000-8001-000000000000',
  scope: 'user',
  project_id: null,
  agent_id: null,
  user_id: '00000042-0000-4000-8001-000000000000',
  reason: 'matter 7',
  active: true,
  created_by: '00000001-0000-4000-8001-000000000000',
  created_at: '2026-10-28T00:00:00Z',
  released_by: null,
  released_at: null,
  release_reason: null,
};

beforeEach(() => {
  recorded = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/console/retention/policies', () => HttpResponse.json({ policies: POLICIES })),
    http.put('*/console/retention/policies/:dataClass', async ({ request }) => {
      recorded.push({ method: 'PUT', url: request.url, body: await request.json() });
      return HttpResponse.json(POLICIES[0]);
    }),
    http.put('*/console/retention/policies/:dataClass/projects/:projectId', async ({ request }) => {
      recorded.push({ method: 'PUT', url: request.url, body: await request.json() });
      return HttpResponse.json(POLICIES[3]);
    }),
    http.delete('*/console/retention/policies/:dataClass/projects/:projectId', ({ request }) => {
      recorded.push({
        method: 'DELETE',
        url: request.url,
        body: { reasonCode: request.headers.get('Elitea-Reason-Code') },
      });
      return new HttpResponse(null, { status: 204 });
    }),
    http.get('*/console/legal_holds', () => HttpResponse.json({ holds: [HOLD] })),
    http.post('*/console/legal_holds', async ({ request }) => {
      recorded.push({ method: 'POST', url: request.url, body: await request.json() });
      return HttpResponse.json({ ...HOLD, id: '00000012-0000-4000-8001-000000000000' }, { status: 201 });
    }),
    http.post('*/console/legal_holds/:id/release', async ({ request }) => {
      recorded.push({ method: 'POST', url: request.url, body: await request.json() });
      return HttpResponse.json({ ...HOLD, active: false });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('AdminRetention - policies', () => {
  it('lists every platform class and the project overrides', async () => {
    renderAdminRoute(<AdminRetention />);
    await screen.findByTestId('admin-retention-row-conversation');
    expect(screen.getByText('LLM gateway request log')).toBeInTheDocument();
    expect(
      screen.getByText('Not saved yet: the deployment setting applies until you save this row.'),
    ).toBeInTheDocument();
    expect(screen.getByLabelText('Maximum (days): LLM gateway request log')).toHaveValue('92');
    const overrides = screen.getByRole('table', { name: 'Project overrides' });
    expect(within(overrides).getByText('00000004…')).toBeInTheDocument();
    expect(within(overrides).getByText('30')).toBeInTheDocument();
  });

  it('saves a platform row with the maximum the operator typed, and an empty maximum as null', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminRetention />);
    const max = await screen.findByLabelText('Maximum (days): Conversations');
    await user.type(max, '365');
    const row = screen.getByTestId('admin-retention-row-conversation');
    await user.click(within(row).getByRole('button', { name: 'Save' }));
    // Shortening is critical and only the server can tell: every save asks (ADR-0059 R3.8b).
    expect(recorded).toHaveLength(0);
    await confirmDangerousAction(user, 'Conversations', { code: 'request' });
    await waitFor(() => expect(recorded).toHaveLength(1));
    expect(recorded[0]!.url).toMatch(/\/console\/retention\/policies\/conversation$/);
    expect(recorded[0]!.body).toEqual({
      min_age_days: 0,
      max_age_days: 365,
      allow_project_override: true,
      reason_code: 'request',
      reason: 'ticket 42',
    });

    const gatewayMax = screen.getByLabelText('Maximum (days): LLM gateway request log');
    await user.clear(gatewayMax);
    const gatewayRow = screen.getByTestId('admin-retention-row-gateway_request_log');
    await user.click(within(gatewayRow).getByRole('button', { name: 'Save' }));
    await confirmDangerousAction(user, 'LLM gateway request log', { text: '' });
    await waitFor(() => expect(recorded).toHaveLength(2));
    expect(recorded[1]!.body).toEqual({
      min_age_days: 1,
      max_age_days: null,
      allow_project_override: false,
      reason_code: 'incident',
      reason: '',
    });
  });

  it('removes a project override', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminRetention />);
    const overrides = await screen.findByRole('table', { name: 'Project overrides' });
    await user.click(within(overrides).getByRole('button', { name: /^Remove:/ }));
    await confirmDangerousAction(user, 'Conversations');
    await waitFor(() => expect(recorded).toHaveLength(1));
    expect(recorded[0]!.method).toBe('DELETE');
    expect(recorded[0]!.body).toEqual({ reasonCode: 'incident' });
    expect(recorded[0]!.url).toMatch(
      /\/console\/retention\/policies\/conversation\/projects\/00000004-0000-4000-8001-000000000000$/,
    );
  });
});

describe('AdminRetention - security signals (ADR-0058, issues 2331 and 2631)', () => {
  it('shows the security_signal row with its label, note and seeded 400 days, and saves it', async () => {
    const signals = policy({
      data_class: 'security_signal',
      min_age_days: 30,
      max_age_days: 400,
      floor_days: 30,
      enforced_by: 'elitea-scheduler security signal epoch sweeper (scheduler.security_signal_retention)',
    });
    server.use(http.get('*/console/retention/policies', () => HttpResponse.json({ policies: [...POLICIES, signals] })));
    const user = userEvent.setup();
    renderAdminRoute(<AdminRetention />);
    const row = await screen.findByTestId('admin-retention-row-security_signal');
    expect(within(row).getByText('Security signals')).toBeInTheDocument();
    expect(
      screen.getByText(
        'Deleted in whole closed epochs (a week for the platform, a month per project) once the newest signal of an epoch is older than the maximum. The seeded 400 days applies without a save.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByLabelText('Maximum (days): Security signals')).toHaveValue('400');
    await user.click(within(row).getByRole('button', { name: 'Save' }));
    await confirmDangerousAction(user, 'Security signals');
    await waitFor(() => expect(recorded).toHaveLength(1));
    expect(recorded[0]!.url).toMatch(/\/console\/retention\/policies\/security_signal$/);
    expect(recorded[0]!.body).toEqual({
      min_age_days: 30,
      max_age_days: 400,
      allow_project_override: false,
      reason_code: 'incident',
      reason: 'ticket 42',
    });
  });
});

describe('AdminRetention - legal holds', () => {
  it('places a user hold with only the ids that scope needs', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminRetention />);
    await user.click(screen.getByRole('tab', { name: 'Legal holds' }));
    await screen.findByTestId('admin-legal-hold-00000011-0000-4000-8001-000000000000');
    await user.click(screen.getByRole('button', { name: 'Place a legal hold' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'User' }));
    await user.type(within(dialog).getByLabelText('User id'), '00000042-0000-4000-8001-000000000000');
    await user.type(within(dialog).getByLabelText('Reason'), 'matter 8');
    await user.click(within(dialog).getByRole('button', { name: 'Place hold' }));
    await waitFor(() => expect(recorded).toHaveLength(1));
    expect(recorded[0]!.url).toMatch(/\/console\/legal_holds$/);
    expect(recorded[0]!.body).toEqual({
      scope: 'user',
      user_id: '00000042-0000-4000-8001-000000000000',
      reason: 'matter 8',
    });
  });

  it('releases a hold with the reason given, after saying deletion resumes', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminRetention />);
    await user.click(screen.getByRole('tab', { name: 'Legal holds' }));
    const row = await screen.findByTestId('admin-legal-hold-00000011-0000-4000-8001-000000000000');
    expect(within(row).getByText('User 00000042…')).toBeInTheDocument();
    await user.click(within(row).getByRole('button', { name: /^Release:/ }));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/resumes on the next retention sweep/)).toBeInTheDocument();
    // The dialog names the hold as the row does, and asks for the 8 characters that the row shows.
    expect(within(dialog).getByText('User 00000042…')).toBeInTheDocument();
    expect(within(dialog).getByLabelText('Type “00000042” to confirm')).toBeInTheDocument();
    await confirmDangerousAction(user, '00000042', { code: 'request', text: 'matter closed' });
    await waitFor(() => expect(recorded).toHaveLength(1));
    expect(recorded[0]!.url).toMatch(/\/console\/legal_holds\/00000011-0000-4000-8001-000000000000\/release$/);
    expect(recorded[0]!.body).toEqual({ reason_code: 'request', reason: 'matter closed' });
  });
});

// Read-only mode (R3.4b, issue 2613): at the read level of `data-retention`
// every field and action of both tabs is disabled, not hidden; the tabs and
// the active-only filter still read.
describe('AdminRetention - view only', () => {
  it('disables the policy and hold writes at the read level', async () => {
    serveConsoleLevel('read', 'data-retention');
    const user = userEvent.setup();
    renderAdminRoute(<AdminRetention />);

    const row = await screen.findByTestId('admin-retention-row-gateway_request_log');
    await findViewOnlyNotice();
    await waitFor(() => expect(within(row).getByRole('button', { name: 'Save' })).toBeDisabled());
    expect(within(row).getByRole('textbox', { name: /Maximum/ })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Set override' })).toBeDisabled();
    expect(screen.getAllByRole('button', { name: /^Remove:/ })[0]).toBeDisabled();
    expect(enabledWriteControls()).toEqual([]);

    await user.click(screen.getByRole('tab', { name: 'Legal holds' }));
    const hold = await screen.findByTestId('admin-legal-hold-00000011-0000-4000-8001-000000000000');
    expect(screen.getByRole('button', { name: 'Place a legal hold' })).toBeDisabled();
    expect(within(hold).getByRole('button', { name: /^Release:/ })).toBeDisabled();
    expect(screen.getByRole('switch', { name: 'Active holds only' })).toBeEnabled();
    expect(recorded).toEqual([]);
  });
});

// An action narrower than its item (R3.4b review): data-retention is `write`
// for either of its permissions, so each tab checks its own.
describe('AdminRetention - one permission of two', () => {
  it('lets a legal-hold manager place holds while the retention policy stays disabled', async () => {
    serveConsoleLevelActions('write', ['data-retention'], ['legal_hold_manage']);
    const user = userEvent.setup();
    renderAdminRoute(<AdminRetention />);

    const row = await screen.findByTestId('admin-retention-row-gateway_request_log');
    await waitFor(() => expect(within(row).getByRole('button', { name: 'Save' })).toBeDisabled());
    expect(screen.getByRole('button', { name: 'Set override' })).toBeDisabled();

    await user.click(screen.getByRole('tab', { name: 'Legal holds' }));
    const hold = await screen.findByTestId('admin-legal-hold-00000011-0000-4000-8001-000000000000');
    expect(screen.getByRole('button', { name: 'Place a legal hold' })).toBeEnabled();
    expect(within(hold).getByRole('button', { name: /^Release:/ })).toBeEnabled();
  });
});
