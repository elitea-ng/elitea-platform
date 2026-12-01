/**
 * Admin › Security › Break-glass (ADR-0059 decision 5, "Path 1"; R3.10a,
 * issue 2541): the request form, the approval queue and the start step.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import type { Elevation } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { BreakGlassApprovalQueue } from './BreakGlassApprovalQueue';
import { BreakGlassOwnRequest } from './BreakGlassOwnRequest';
import { BreakGlassStartStep, type StartNavigator } from './BreakGlassStartStep';
import { renderAdminRoute } from './__tests__/testRouter';
import { serveConsoleLevel } from './__tests__/viewOnly';

const BASE = '/api/v2/admin/access/elevations';

function elevation(overrides: Partial<Elevation>): Elevation {
  return {
    id: '0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a',
    state: 'requested',
    path: 'approved',
    level: null,
    reason_code: 'incident',
    reason: 'The model provider is down and the routing must be changed now.',
    ticket: 'INC-4711',
    duration_minutes: 60,
    person: { id: 12, name: 'Rui Responder', email: 'rui@example.com' },
    approver: null,
    denial_reason_code: null,
    requested_at: '2026-11-25T10:00:00Z',
    request_expires_at: '2026-11-25T10:30:00Z',
    decided_at: null,
    started_at: null,
    expires_at: null,
    ended_at: null,
    end_reason: null,
    review_state: null,
    time_left_seconds: 1500,
    ...overrides,
  };
}

function serveMine(request: Elevation | null, maxMinutes = 120): void {
  server.use(
    http.get(`${BASE}/mine`, () =>
      HttpResponse.json({
        request,
        approving_roles: ['admin', 'super_admin'],
        default_duration_minutes: 60,
        max_duration_minutes: maxMinutes,
      }),
    ),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  serveConsoleLevel('write', 'break-glass');
  window.sessionStorage.clear();
});

afterEach(() => {
  resetGeneratedClient();
});

describe('the request form', () => {
  it('holds the duration to the cap of the section and sends the reason code, text, ticket and duration', async () => {
    const user = userEvent.setup();
    serveMine(null, 120);
    const bodies: unknown[] = [];
    server.use(
      http.post(BASE, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json(elevation({ reason_code: 'recovery' }), { status: 201 });
      }),
    );
    renderAdminRoute(<BreakGlassOwnRequest />);

    const duration = await screen.findByTestId('break-glass-duration');
    // The default comes from the section, with the cap named beside it.
    expect(duration).toHaveValue(60);
    expect(screen.getByText(/At most 120 minutes\. There is no extension/)).toBeInTheDocument();

    await user.click(screen.getByRole('combobox', { name: 'Reason code' }));
    await user.click(await screen.findByRole('option', { name: 'Recovery' }));
    await user.type(screen.getByTestId('break-glass-reason'), 'Restore the identity provider');
    await user.type(screen.getByTestId('break-glass-ticket'), 'INC-9');

    // Over the cap: the form says why and sends nothing.
    await user.clear(duration);
    await user.type(duration, '121');
    expect(screen.getByText('At most 120 minutes on this deployment.')).toBeInTheDocument();
    expect(screen.getByTestId('break-glass-request-submit')).toBeDisabled();

    await user.clear(duration);
    await user.type(duration, '90');
    const submit = screen.getByTestId('break-glass-request-submit');
    await waitFor(() => expect(submit).toBeEnabled());
    await user.click(submit);

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      reason_code: 'recovery',
      reason: 'Restore the identity provider',
      ticket: 'INC-9',
      duration_minutes: 90,
    });
  });

  it('shows the server refusal of a request over the cap', async () => {
    const user = userEvent.setup();
    serveMine(null);
    server.use(
      http.post(BASE, () =>
        HttpResponse.json({ error: 'over the cap', code: 'elevation_duration_over_cap' }, { status: 400 }),
      ),
    );
    renderAdminRoute(<BreakGlassOwnRequest />);
    await user.type(await screen.findByTestId('break-glass-reason'), 'Repair');
    await user.click(screen.getByTestId('break-glass-request-submit'));
    expect(await screen.findByTestId('break-glass-request-error')).toHaveTextContent(
      'The duration is longer than this deployment allows.',
    );
  });

  it('shows the waiting request instead of a form, with the roles that can approve it', async () => {
    serveMine(elevation({}));
    renderAdminRoute(<BreakGlassOwnRequest />);
    expect(await screen.findByTestId('break-glass-own-waiting')).toHaveTextContent(
      'These roles can approve it: admin, super_admin',
    );
    expect(screen.queryByTestId('break-glass-request-form')).not.toBeInTheDocument();
  });

  it('shows a denial with its reason above a new form', async () => {
    serveMine(elevation({ state: 'denied', denial_reason_code: 'standing_access_suffices' }));
    renderAdminRoute(<BreakGlassOwnRequest />);
    expect(await screen.findByTestId('break-glass-own-denied')).toHaveTextContent('own access is enough');
    expect(screen.getByTestId('break-glass-request-form')).toBeInTheDocument();
  });
});

describe('the approval queue', () => {
  const other = elevation({ id: '0193a1c4-7a5e-7cc1-9a51-000000000001', requested_at: '2026-11-25T09:58:00Z' });
  const own = elevation({
    id: '0193a1c4-7a5e-7cc1-9a51-000000000002',
    person: { id: 11, name: 'Ada Admin', email: 'ada@example.com' },
  });

  function serveQueue(approvals: string[]): void {
    serveMine(own);
    server.use(
      http.get(`${BASE}/pending`, () => HttpResponse.json({ total: 1, rows: [other], approval_level: 'super_admin' })),
      http.post(`${BASE}/:id/approve`, ({ params }) => {
        approvals.push(String(params.id));
        return HttpResponse.json(elevation({ ...other, state: 'approved', level: 'super_admin' }));
      }),
    );
  }

  it('disables Approve on the caller’s own request and says why', async () => {
    serveQueue([]);
    renderAdminRoute(<BreakGlassApprovalQueue withOwn />);
    const card = await screen.findByTestId(`break-glass-request-${own.id}`);
    expect(within(card).getByTestId('break-glass-approve')).toBeDisabled();
    expect(within(card).getByTestId('break-glass-deny')).toBeDisabled();
    expect(within(card).getByTestId('break-glass-own-request')).toHaveTextContent('You cannot approve it');
    // Another person's request is open to an answer.
    const theirs = screen.getByTestId(`break-glass-request-${other.id}`);
    expect(within(theirs).getByTestId('break-glass-approve')).toBeEnabled();
  });

  it('shows the level the approval gives before the approver confirms', async () => {
    const user = userEvent.setup();
    const approvals: string[] = [];
    serveQueue(approvals);
    renderAdminRoute(<BreakGlassApprovalQueue withOwn />);
    const card = await screen.findByTestId(`break-glass-request-${other.id}`);
    expect(within(card).getByTestId('break-glass-approval-level')).toHaveTextContent(
      'Your approval gives the Global administrator level.',
    );

    await user.click(within(card).getByTestId('break-glass-approve'));
    const dialog = await screen.findByTestId('break-glass-answer-dialog');
    expect(within(dialog).getByTestId('break-glass-approve-level')).toHaveTextContent(
      'Rui Responder gets the Global administrator level for 60 minutes',
    );
    expect(approvals).toEqual([]);
    await user.click(within(dialog).getByRole('button', { name: 'Approve' }));
    await waitFor(() => expect(approvals).toEqual([other.id]));
    expect(await within(card).findByTestId('break-glass-request-answered')).toHaveTextContent('Approved');
  });
});

describe('the start step', () => {
  const approved = elevation({
    state: 'approved',
    level: 'admin',
    approver: { id: 11, name: 'Ada Admin', email: 'ada@example.com' },
    request_expires_at: null,
  });

  function staleStart(method: string): { starts: number } {
    const calls = { starts: 0 };
    server.use(
      http.post(`${BASE}/:id/start`, () => {
        calls.starts += 1;
        return HttpResponse.json(
          { error: { type: 'authentication_error', code: 'reauthentication_required', message: 'sign in again' } },
          {
            status: 401,
            headers: { 'X-Elitea-Reauthentication-Max-Age': '900', 'X-Elitea-Reauthentication-Method': method },
          },
        );
      }),
    );
    return calls;
  }

  function fakeNavigator(): StartNavigator & { readonly visited: string[] } {
    const visited: string[] = [];
    return {
      visited,
      assign: (url) => void visited.push(url),
      currentPath: () => '/admin/app/security/break-glass',
    };
  }

  it('asks for a fresh sign-in when the server answers the recent-authentication refusal', async () => {
    const user = userEvent.setup();
    const calls = staleStart('oidc');
    const navigator = fakeNavigator();
    renderAdminRoute(<BreakGlassStartStep request={approved} navigator={navigator} />);
    await user.click(await screen.findByTestId('break-glass-start'));
    await waitFor(() =>
      expect(navigator.visited).toEqual([
        '/auth/oidc/login?max_age=900&target_to=%2Fadmin%2Fapp%2Fsecurity%2Fbreak-glass',
      ]),
    );
    expect(calls.starts).toBe(1);
  });

  it('starts once by itself back from the sign-in, and never sends the person round again by itself', async () => {
    const first = fakeNavigator();
    staleStart('oidc');
    const view = renderAdminRoute(<BreakGlassStartStep request={approved} navigator={first} />);
    await userEvent.setup().click(await screen.findByTestId('break-glass-start'));
    await waitFor(() => expect(first.visited).toHaveLength(1));
    view.unmount();

    // Back on the page: the start runs once; a second refusal is shown.
    const calls = staleStart('oidc');
    const back = fakeNavigator();
    renderAdminRoute(<BreakGlassStartStep request={approved} navigator={back} />);
    expect(await screen.findByTestId('break-glass-start-again')).toBeInTheDocument();
    expect(calls.starts).toBe(1);
    expect(back.visited).toEqual([]);
  });

  it('says what to do on SAML, which cannot renew the session yet, instead of signing in', async () => {
    const user = userEvent.setup();
    staleStart('saml');
    const navigator = fakeNavigator();
    renderAdminRoute(<BreakGlassStartStep request={approved} navigator={navigator} />);
    await user.click(await screen.findByTestId('break-glass-start'));
    expect(await screen.findByTestId('break-glass-start-saml')).toHaveTextContent(
      'a SAML sign-in cannot renew this session yet',
    );
    expect(navigator.visited).toEqual([]);
  });

  it('names a start from another session', async () => {
    const user = userEvent.setup();
    server.use(
      http.post(`${BASE}/:id/start`, () =>
        HttpResponse.json({ error: 'other session', code: 'elevation_other_session' }, { status: 403 }),
      ),
    );
    renderAdminRoute(<BreakGlassStartStep request={approved} navigator={fakeNavigator()} />);
    await user.click(await screen.findByTestId('break-glass-start'));
    expect(await screen.findByTestId('break-glass-start-error')).toHaveTextContent(
      'Start the elevation in the browser session that made the request.',
    );
  });
});
