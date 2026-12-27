/**
 * Console › Security › Break-glass (ADR-0059 decision 5, "Path 1"; R3.10a,
 * issue 2541): the request form, the approval queue and the start step.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import type { Elevation } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { BreakGlassApprovalQueue } from './BreakGlassApprovalQueue';
import { BreakGlassOwnRequest } from './BreakGlassOwnRequest';
import { BreakGlassStartStep, type StartNavigator } from './BreakGlassStartStep';
import { renderAdminRoute } from './__tests__/testRouter';
import { consoleGolden } from './__tests__/consoleActions';
import { serveConsoleLevel, serveConsoleLevelActions } from './__tests__/viewOnly';
import { createAdminRouter } from './router';

const BASE = '/api/v2/console/access/elevations';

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
    person: { id: '00000012-0000-4000-8001-000000000000', name: 'Rui Responder', email: 'rui@example.com' },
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

  it('starts at the cap when the default is above it, and takes digits only', async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${BASE}/mine`, () =>
        HttpResponse.json({ request: null, approving_roles: [], default_duration_minutes: 120, max_duration_minutes: 60 }),
      ),
    );
    renderAdminRoute(<BreakGlassOwnRequest />);
    const duration = await screen.findByTestId('break-glass-duration');
    expect(duration).toHaveValue(60);
    await user.type(screen.getByTestId('break-glass-reason'), 'Repair');
    expect(screen.getByTestId('break-glass-request-submit')).toBeEnabled();
    // What a browser's number field reports for a typed exponent.
    fireEvent.change(duration, { target: { value: '1e1' } });
    expect(screen.getByText('Enter a whole number of minutes, at least 1.')).toBeInTheDocument();
    expect(screen.getByTestId('break-glass-request-submit')).toBeDisabled();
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
      'These roles can approve it: Platform administrator, Global administrator',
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
    person: { id: '00000011-0000-4000-8001-000000000000', name: 'Ada Admin', email: 'ada@example.com' },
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

  it('keeps the answered request and its confirmation when it leaves the queue', async () => {
    const user = userEvent.setup();
    const approvals: string[] = [];
    serveQueue(approvals);
    // After the answer the queue no longer holds the request.
    server.use(
      http.get(`${BASE}/pending`, () =>
        HttpResponse.json(
          approvals.length > 0
            ? { total: 0, rows: [], approval_level: 'super_admin' }
            : { total: 1, rows: [other], approval_level: 'super_admin' },
        ),
      ),
    );
    renderAdminRoute(<BreakGlassApprovalQueue withOwn />);
    const card = await screen.findByTestId(`break-glass-request-${other.id}`);
    await user.click(within(card).getByTestId('break-glass-approve'));
    await user.click(within(await screen.findByTestId('break-glass-answer-dialog')).getByRole('button', { name: 'Approve' }));
    expect(await screen.findByTestId('break-glass-request-answered')).toHaveTextContent('Approved');
    expect(screen.getByTestId(`break-glass-request-${other.id}`)).toBeInTheDocument();
    expect(screen.queryByTestId('break-glass-request-gone-note')).not.toBeInTheDocument();
  });

  it('keeps the refusal of a late answer on screen when the request leaves the queue', async () => {
    const user = userEvent.setup();
    let decided = false;
    serveMine(null);
    server.use(
      http.get(`${BASE}/pending`, () =>
        HttpResponse.json(decided ? { total: 0, rows: [] } : { total: 1, rows: [other], approval_level: 'admin' }),
      ),
      http.post(`${BASE}/:id/approve`, () => {
        decided = true;
        return HttpResponse.json({ error: 'decided', code: 'elevation_request_decided' }, { status: 409 });
      }),
    );
    renderAdminRoute(<BreakGlassApprovalQueue withOwn />);
    const card = await screen.findByTestId(`break-glass-request-${other.id}`);
    await user.click(within(card).getByTestId('break-glass-approve'));
    const dialog = await screen.findByTestId('break-glass-answer-dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Approve' }));
    expect(await within(dialog).findByTestId('break-glass-answer-error')).toBeInTheDocument();
    // Closed, the card says why it takes no answer, with its buttons off.
    await user.keyboard('{Escape}');
    expect(await within(card).findByTestId('break-glass-request-gone-note')).toBeInTheDocument();
    expect(within(card).getByTestId('break-glass-approve')).toBeDisabled();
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
    approver: { id: '00000011-0000-4000-8001-000000000000', name: 'Ada Admin', email: 'ada@example.com' },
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
      currentPath: () => '/console/security/break-glass',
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

  it('sends a SAML session to the SAML sign-in that renews it', async () => {
    const user = userEvent.setup();
    staleStart('saml');
    const navigator = fakeNavigator();
    renderAdminRoute(<BreakGlassStartStep request={approved} navigator={navigator} />);
    await user.click(await screen.findByTestId('break-glass-start'));
    await waitFor(() =>
      expect(navigator.visited).toEqual([
        '/auth/saml/login?max_age=900&target_to=%2Fadmin%2Fapp%2Fsecurity%2Fbreak-glass',
      ]),
    );
    expect(screen.queryByTestId('break-glass-start-saml')).not.toBeInTheDocument();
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

describe('the page of one request', () => {
  const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

  async function mountRequestPage(id: string): Promise<void> {
    window.history.replaceState(null, '', `/console/break-glass/requests/${id}`);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <RouterProvider router={createAdminRouter()} />
        </ThemeProvider>
      </QueryClientProvider>,
    );
    await screen.findByRole('heading', { name: 'Break-glass request' }, { timeout: 10_000 });
  }

  it('shows a requester the start step of their approved request, and reads no approval queue', async () => {
    serveConsoleLevelActions('write', ['break-glass'], ['break_glass_request']);
    const approved = elevation({ state: 'approved', level: 'admin', request_expires_at: null });
    serveMine(approved);
    const queueReads: string[] = [];
    server.events.on('request:start', ({ request }) => {
      if (new URL(request.url).pathname.endsWith('/elevations/pending')) queueReads.push(request.url);
    });
    await mountRequestPage(approved.id);
    expect(await screen.findByTestId('break-glass-start-step')).toBeInTheDocument();
    expect(queueReads).toEqual([]);
    server.events.removeAllListeners();
  });

  it('says nothing is gone to an approver before the console document answers', async () => {
    const waiting = elevation({ id: '0193a1c4-7a5e-7cc1-9a51-000000000003' });
    let answer: () => void = () => undefined;
    const answered = new Promise<void>((resolve) => {
      answer = resolve;
    });
    serveMine(null);
    server.use(
      http.get('*/console/capabilities', async () => {
        await answered;
        return HttpResponse.json(consoleGolden('admin'));
      }),
      http.get(`${BASE}/pending`, () => HttpResponse.json({ total: 1, rows: [waiting], approval_level: 'super_admin' })),
    );
    await mountRequestPage(waiting.id);
    expect(screen.queryByTestId('break-glass-request-gone')).not.toBeInTheDocument();
    answer();
    expect(await screen.findByTestId(`break-glass-request-${waiting.id}`)).toBeInTheDocument();
    expect(screen.queryByTestId('break-glass-request-gone')).not.toBeInTheDocument();
  });

  it('says a request that waits no more is gone to a caller who may not approve', async () => {
    serveConsoleLevelActions('write', ['break-glass'], ['break_glass_request']);
    serveMine(null);
    await mountRequestPage('0193a1c4-7a5e-7cc1-9a51-0000000000ff');
    await waitFor(() => expect(screen.getByTestId('break-glass-request-gone')).toBeInTheDocument());
    expect(screen.queryByTestId('break-glass-queue-error')).not.toBeInTheDocument();
  });
});
