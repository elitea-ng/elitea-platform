/**
 * Admin › Home, break-glass (ADR-0059 decision 6, the failure states;
 * decision 5, "Path 1"; R3.3b, issue 2612), through the REAL admin router from
 * the capability documents the server's own tests write
 * (`services/elitea-main/internal/api/v2/adminaccess/testdata/console`) and
 * the served permission list (`window.admin_ui_config.permissions`).
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import { render, screen, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { Elevation } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { createAdminRouter } from './router';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const GOLDEN = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata/console');

interface ConsoleDocument {
  readonly areas: { readonly id: string; readonly items: { readonly id: string; level: string }[] }[];
  readonly elevation: unknown;
  readonly [key: string]: unknown;
}

function golden(role: string): ConsoleDocument {
  return JSON.parse(readFileSync(join(GOLDEN, `${role}.golden.json`), 'utf8')) as ConsoleDocument;
}

function serveDocument(document: ConsoleDocument): void {
  server.use(http.get('*/admin/console', () => HttpResponse.json(document)));
}

function servePermissions(...permissions: string[]): void {
  (window as { admin_ui_config?: unknown }).admin_ui_config = { permissions, access: 'granted' };
}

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
    time_left_seconds: 1200,
    ...overrides,
  };
}

function serveMine(request: Elevation | null): void {
  server.use(
    http.get('*/admin/access/elevations/mine', () =>
      HttpResponse.json({
        request,
        approving_roles: ['admin', 'super_admin'],
        default_duration_minutes: 60,
        max_duration_minutes: 240,
      }),
    ),
  );
}

/** Every queue read, each with a total of its own so a mixed-up count shows. */
function serveQueues(): void {
  server.use(
    http.get('*/admin/moderation_statuses/administration', () => HttpResponse.json({ rows: [], total: 5 })),
    http.get('*/admin/connector_requests', () => HttpResponse.json({ rows: [], total: 2 })),
    http.get('*/admin/delegation_review', () =>
      HttpResponse.json({
        pending: 0,
        legacy: 0,
        stale: 0,
        mode: 'enforce',
        mode_stored: false,
        principal_bound: true,
        report_window_days: 14,
        projects: [],
      }),
    ),
    http.get('*/admin/access/elevations/pending', () => HttpResponse.json({ rows: [], total: 3, approval_level: 'admin' })),
    http.get('*/admin/access/elevations', ({ request }) =>
      new URL(request.url).searchParams.get('awaiting_review') === 'true'
        ? HttpResponse.json({ rows: [], total: 4 })
        : HttpResponse.json({ error: 'the history is not a queue' }, { status: 500 }),
    ),
    http.get('*/admin/access/reverts', ({ request }) =>
      new URL(request.url).searchParams.get('open') === 'true'
        ? HttpResponse.json({ rows: [], total: 6 })
        : HttpResponse.json({ error: 'Home counts the open entries' }, { status: 500 }),
    ),
  );
}

function mountAdmin(path: string): ReturnType<typeof createAdminRouter> {
  window.history.replaceState(null, '', `/admin/app${path}`);
  const router = createAdminRouter();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return router;
}

const BREAK_GLASS_QUEUES = ['break-glass-approvals', 'break-glass-reviews', 'break-glass-reverts'];

function renderedBreakGlassQueues(): string[] {
  return screen
    .queryAllByTestId(/^admin-home-queue-break-glass-(?!.*count)/)
    .map((queue) => queue.getAttribute('data-testid')!.replace('admin-home-queue-', ''));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  serveQueues();
  window.sessionStorage.clear();
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
  delete (window as { admin_ui_config?: unknown }).admin_ui_config;
});

describe('Home of a caller who holds only emergency_access', () => {
  it('is the request form, with the link to the sealed sign-in runbook', async () => {
    serveDocument(golden('emergency_access'));
    servePermissions('access.breakglass.request');
    serveMine(null);
    const router = mountAdmin('/');
    expect(await screen.findByTestId('admin-home-emergency', undefined, { timeout: 10_000 })).toBeInTheDocument();
    // Home, not a redirect to the item.
    expect(router.state.location.pathname).toBe('/');
    expect(screen.getByRole('heading', { level: 1, name: 'Home' })).toBeInTheDocument();
    expect(await screen.findByTestId('break-glass-request-form')).toBeInTheDocument();
    const runbook = screen.getByTestId('admin-home-runbook');
    expect(runbook).toHaveTextContent('Sealed sign-in runbook');
    expect(runbook.getAttribute('href')).toMatch(/deployment\/break-glass-runbook#sign-in-with-a-sealed-credential$/);
    // Nothing else is in this console: no area cards, no queues.
    expect(screen.queryByTestId('admin-home-areas')).not.toBeInTheDocument();
    expect(renderedBreakGlassQueues()).toEqual([]);
  }, testTimeout(30_000));
});

describe('the caller’s own request on Home', () => {
  beforeEach(() => {
    serveDocument(golden('admin'));
    servePermissions('access.breakglass.request');
  });

  it('offers "Request elevation" when there is no request', async () => {
    serveMine(null);
    mountAdmin('/');
    const own = await screen.findByTestId('admin-home-own-request', undefined, { timeout: 10_000 });
    const link = await within(own).findByTestId('admin-home-request-elevation');
    expect(link).toHaveTextContent('Request elevation');
    expect(link).toHaveAttribute('href', '/admin/app/security/break-glass');
  }, testTimeout(30_000));

  it('shows a pending request with the time left and the roles that can approve it', async () => {
    serveMine(elevation({ state: 'requested', time_left_seconds: 1200 }));
    mountAdmin('/');
    const own = await screen.findByTestId('admin-home-own-request', undefined, { timeout: 10_000 });
    expect(await within(own).findByTestId('break-glass-own-waiting')).toHaveTextContent(
      'Your request waits for a second person to approve it: 20 min 00 s left. These roles can approve it: Platform administrator, Global administrator.',
    );
    expect(own).toHaveAttribute('data-state', 'requested');
    // No new request while one waits.
    expect(within(own).queryByTestId('admin-home-request-elevation')).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('shows a denial with its reason code and offers a new request', async () => {
    serveMine(elevation({ state: 'denied', denial_reason_code: 'standing_access_suffices', request_expires_at: null }));
    mountAdmin('/');
    const own = await screen.findByTestId('admin-home-own-request', undefined, { timeout: 10_000 });
    expect(await within(own).findByTestId('break-glass-own-denied')).toHaveTextContent(
      'Your last request was denied: The person’s own access is enough.',
    );
    expect(within(own).getByTestId('admin-home-request-elevation')).toHaveTextContent('Make a new request');
  }, testTimeout(30_000));

  it('shows a request that expired unanswered and offers a new request', async () => {
    serveMine(elevation({ state: 'request_expired', request_expires_at: null, time_left_seconds: 0 }));
    mountAdmin('/');
    const own = await screen.findByTestId('admin-home-own-request', undefined, { timeout: 10_000 });
    expect(await within(own).findByTestId('break-glass-own-expired')).toBeInTheDocument();
    expect(within(own).getByTestId('admin-home-request-elevation')).toHaveTextContent('Make a new request');
  }, testTimeout(30_000));

  it('shows the start step of an approved request that has not started', async () => {
    serveMine(elevation({ state: 'approved', level: 'admin', request_expires_at: null, decided_at: '2026-11-25T10:05:00Z' }));
    mountAdmin('/');
    const own = await screen.findByTestId('admin-home-own-request', undefined, { timeout: 10_000 });
    const step = await within(own).findByTestId('break-glass-start-step');
    expect(within(step).getByTestId('break-glass-start')).toBeEnabled();
    expect(within(own).queryByTestId('admin-home-request-elevation')).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('shows the active elevation of the session from the capability document', async () => {
    serveDocument({
      ...golden('admin'),
      elevation: {
        id: '0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a',
        level: 'admin',
        expires_at: '2026-11-25T11:06:00Z',
        server_time: '2026-11-25T10:36:00Z',
      },
    });
    serveMine(elevation({ state: 'active', level: 'admin', time_left_seconds: 1800 }));
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home-elevation', undefined, { timeout: 10_000 })).toHaveTextContent(
      'This session holds a break-glass elevation at the Platform administrator level: 30 min 00 s left.',
    );
  }, testTimeout(30_000));
});

describe('the break-glass queues on Home', () => {
  it('shows each queue with its count to a caller who can act on all three', async () => {
    serveDocument(golden('super_admin'));
    servePermissions('access.breakglass.approve', 'access.breakglass.review', 'access.breakglass.manage', 'access.roles.view');
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home-queues', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(renderedBreakGlassQueues()).toEqual(BREAK_GLASS_QUEUES);
    await vi.waitFor(() => {
      expect(screen.getByTestId('admin-home-queue-count-break-glass-approvals')).toHaveTextContent('3');
      expect(screen.getByTestId('admin-home-queue-count-break-glass-reviews')).toHaveTextContent('4');
      expect(screen.getByTestId('admin-home-queue-count-break-glass-reverts')).toHaveTextContent('6');
    });
    // The caller asks for nothing: no request card.
    expect(screen.queryByTestId('admin-home-own-request')).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('shows the security auditor the reviews only', async () => {
    serveDocument(golden('security_auditor'));
    servePermissions('access.breakglass.review', 'access.roles.view', 'models.admin.audit_trail.view');
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home-queues', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(renderedBreakGlassQueues()).toEqual(['break-glass-reviews']);
  }, testTimeout(30_000));

  it('shows no reviews to a reviewer without the permission of the elevation list', async () => {
    serveDocument(golden('security_auditor'));
    servePermissions('access.breakglass.review', 'models.admin.audit_trail.view');
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(renderedBreakGlassQueues()).toEqual([]);
  }, testTimeout(30_000));

  it('shows none to a caller who cannot act: no permission, an unknown list, or the item at read', async () => {
    const requests: string[] = [];
    server.events.on('request:start', ({ request }) => requests.push(new URL(request.url).pathname));
    // The permissions of the queues are not served: the item opens, the queues do not.
    serveDocument(golden('admin'));
    servePermissions('admin.auth.users');
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(renderedBreakGlassQueues()).toEqual([]);
    // A queue the caller cannot act on is not even read.
    expect(requests.filter((path) => path.includes('/admin/access/'))).toEqual([]);
    server.events.removeAllListeners();
  }, testTimeout(30_000));

  it('shows none while the permission list is unknown', async () => {
    serveDocument(golden('super_admin'));
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(renderedBreakGlassQueues()).toEqual([]);
  }, testTimeout(30_000));

  it('shows none when the document gives the Break-glass item at read', async () => {
    const document = golden('super_admin');
    serveDocument({
      ...document,
      areas: document.areas.map((area) => ({
        ...area,
        items: area.items.map((entry) => (entry.id === 'break-glass' ? { ...entry, level: 'read' } : entry)),
      })),
    });
    servePermissions('access.breakglass.approve', 'access.breakglass.review', 'access.breakglass.manage');
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(renderedBreakGlassQueues()).toEqual([]);
  }, testTimeout(30_000));
});
