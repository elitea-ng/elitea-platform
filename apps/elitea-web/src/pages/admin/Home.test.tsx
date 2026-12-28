/**
 * Console › Home (ADR-0059 decision 6; R3.3a, issue 2533) through the REAL
 * admin router, from each built-in role's capability document: the golden
 * files the server's own tests write
 * (`services/elitea-main/internal/api/v2/adminaccess/testdata/console`).
 *
 *  - Each role sees one card per work view its document opens, with the pages it
 *    opens there.
 *  - Only the queues the document gives at `write` show, each with the
 *    total its list route returns.
 *  - An empty document (a role that opens no area; `emergency_access` opens
 *    Break-glass since R3.10a, so its golden less its areas) shows the
 *    no-access page: the support contact, no administrator name, no
 *    navigation.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeAll, beforeEach, describe, expect, it } from 'vitest';

import {
  getGetClientDiscoveryMockHandler,
  getGetClientDiscoveryResponseMock,
} from '@/shared/api/generated/discovery/discovery.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { createAdminRouter } from './router';
import { rememberPageOfWorkView } from './adminWorkViewMemory';
import { workViewOfPage } from './adminWorkViews';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const GOLDEN = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata/console');

interface ConsoleDocument {
  readonly areas: { readonly id: string; readonly items: { readonly id: string; level: string }[] }[];
  readonly [key: string]: unknown;
}

function golden(role: string): ConsoleDocument {
  return JSON.parse(readFileSync(join(GOLDEN, `${role}.golden.json`), 'utf8')) as ConsoleDocument;
}

/** A document that opens no area: the emergency persona's, less Break-glass. */
function emptyDocument(): ReturnType<typeof golden> {
  return { ...golden('emergency_access'), areas: [] };
}

function serveDocument(document: ConsoleDocument): void {
  server.use(http.get('*/console/capabilities', () => HttpResponse.json(document)));
}

/**
 * The router the running test mounted. afterEach waits for it to settle
 * before it unmounts: a transition (the landing redirect, a pending loader)
 * still in flight when the test ends would set React state after jsdom is
 * torn down and fail the run with an unhandled `window is not defined`.
 */
let mounted: ReturnType<typeof createAdminRouter> | undefined;

function mountAdmin(path: string): ReturnType<typeof createAdminRouter> {
  window.history.replaceState(null, '', `/console${path}`);
  const router = createAdminRouter();
  mounted = router;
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

/** The queue reads, each with a total of its own so a mixed-up count shows. */
function serveQueues(): void {
  server.use(
    http.get('*/console/moderation_statuses/console', () => HttpResponse.json({ rows: [], total: 5 })),
    http.get('*/console/connector_requests', () => HttpResponse.json({ rows: [], total: 2 })),
    http.get('*/console/security_signals/aggregates', () => HttpResponse.json({ open_high_severity: 6 })),
    http.get('*/console/delegation_review', () =>
      HttpResponse.json({
        pending: 3,
        legacy: 0,
        stale: 4,
        mode: 'enforce',
        mode_stored: false,
        principal_bound: true,
        report_window_days: 14,
        projects: [],
      }),
    ),
  );
}

function discoveryWithContact(contact: string) {
  const document = getGetClientDiscoveryResponseMock();
  return { ...document, client_policy: { ...document.client_policy, support_contact: contact } };
}

/** The work-view cards on screen: each view id with the number of pages it says it holds. */
function renderedCards(): Record<string, number> {
  const out: Record<string, number> = {};
  for (const card of screen.queryAllByTestId(/^admin-home-view-(?!label|link)/)) {
    out[card.getAttribute('data-testid')!.replace('admin-home-view-', '')] = Number(card.getAttribute('data-pages'));
  }
  return out;
}

function renderedQueues(): string[] {
  return screen
    .queryAllByTestId(/^admin-home-queue-(?!count-)/)
    .map((queue) => queue.getAttribute('data-testid')!.replace('admin-home-queue-', ''));
}

/** The cards a document shows: each work view with the number of pages the document opens in it. */
function expectedCards(document: ConsoleDocument, skip: ReadonlySet<string> = new Set()): Record<string, number> {
  const out: Record<string, number> = {};
  for (const entry of document.areas.flatMap((area) => area.items)) {
    const view = workViewOfPage(entry.id);
    if (view === undefined || skip.has(entry.id)) continue;
    out[view] = (out[view] ?? 0) + 1;
  }
  return out;
}

/** The break-glass queues a holder of every break-glass action decides (R3.3b). */
const BREAK_GLASS_QUEUES = ['break-glass-approvals', 'break-glass-reviews', 'break-glass-reverts'];

const QUEUES_AT_WRITE: Record<string, readonly string[]> = {
  super_admin: ['app-requests', 'connector-requests', 'delegation-review', 'security-signals', ...BREAK_GLASS_QUEUES],
  admin: ['app-requests', 'connector-requests', 'delegation-review', 'security-signals', ...BREAK_GLASS_QUEUES],
  llm_manager: [],
  project_administrator: ['app-requests'],
  // The auditor reviews elevations and reads the signals; it decides nothing else.
  security_auditor: ['security-signals', 'break-glass-reviews'],
};

/**
 * The router loads the lazy chunk of the route it lands on (here the index
 * route's `./Users`, a large module graph) after the page the test asserts
 * on is already on screen. On a cold module cache, and on a loaded machine,
 * that import took longer than the settle wait of `afterEach` and the first
 * test of the file ended with the router still `pending`. The chunk is
 * imported once before any test, so every test finds it in the module cache.
 */
beforeAll(async () => {
  await import('./Users');
}, testTimeout(60_000));

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  serveQueues();
  server.use(getGetClientDiscoveryMockHandler(discoveryWithContact('Service desk: help@example.com')));
});

afterEach(async () => {
  const router = mounted;
  mounted = undefined;
  try {
    if (router) {
      await waitFor(() => {
        expect(router.state.status).toBe('idle');
        expect(router.state.isLoading).toBe(false);
      });
    }
  } finally {
    cleanup();
    resetGeneratedClient();
    window.localStorage.clear();
  }
});

describe('Console › Home', () => {
  for (const [role, queues] of Object.entries(QUEUES_AT_WRITE)) {
    it(
      `shows the ${role} persona a card per work view of its document, and the queues it decides`,
      async () => {
        const document = golden(role);
        serveDocument(document);
        mountAdmin('/');
        expect(await screen.findByTestId('admin-home', undefined, { timeout: 10_000 })).toBeInTheDocument();
        expect(screen.getByRole('heading', { level: 1, name: 'Home' })).toBeInTheDocument();
        // Identity-trust, and the second pages of Credentials and Audit (issue 4200), are tabs: no page, no view.
        expect(renderedCards()).toEqual(expectedCards(document));
        expect(renderedQueues()).toEqual(queues);
        expect(screen.getByTestId('admin-nav')).toBeInTheDocument();
      },
      testTimeout(30_000),
    );
  }

  // ADR-0059 R3.12 (issue 2543): the auditor also opens Access, so it has two
  // areas and lands on Home, where the Security area is its card.
  it('shows the security auditor the Security area with no Data retention and no Credential inventory', async () => {
    serveDocument(golden('security_auditor'));
    mountAdmin('/');
    await screen.findByTestId('admin-home', undefined, { timeout: 10_000 });
    expect(renderedCards()).toEqual({ people_projects: 1, security: 3 });
    expect(screen.queryByTestId('admin-home-item-data-retention')).not.toBeInTheDocument();
    expect(screen.queryByTestId('admin-home-item-credential-inventory')).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('shows an LLM manager three views, each with its line and its page count', async () => {
    serveDocument(golden('llm_manager'));
    mountAdmin('/');
    await screen.findByTestId('admin-home', undefined, { timeout: 10_000 });
    expect(renderedCards()).toEqual({ people_projects: 1, agents: 1, models_spend: 7 });
    const models = screen.getByTestId('admin-home-view-models_spend');
    expect(within(models).getByRole('heading', { name: 'Models and spend' })).toBeInTheDocument();
    expect(models).toHaveTextContent('Providers, prices, usage, logs and budgets.');
    expect(models).toHaveTextContent('7 pages');
    expect(screen.getByTestId('admin-home-view-people_projects')).toHaveTextContent('1 page');
    // Agent rules is the one page of Agents the role opens (the circuit breaker is a table on it).
    expect(screen.getByTestId('admin-home-view-agents')).toHaveTextContent('1 page');
    // No view the document opens nothing in.
    expect(screen.queryByTestId('admin-home-view-security')).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('opens the first page of a view, and the page last used there once there is one', async () => {
    serveDocument(golden('llm_manager'));
    mountAdmin('/');
    await screen.findByTestId('admin-home', undefined, { timeout: 10_000 });
    expect(screen.getByTestId('admin-home-view-link-models_spend')).toHaveAttribute('href', '/console/models/providers');
    cleanup();
    rememberPageOfWorkView('models_spend', 'budgets-alerts');
    mountAdmin('/');
    await screen.findByTestId('admin-home', undefined, { timeout: 10_000 });
    expect(screen.getByTestId('admin-home-view-link-models_spend')).toHaveAttribute('href', '/console/budgets');
    window.sessionStorage.clear();
  }, testTimeout(30_000));

  it('lands a caller whose only area is Security on that area, not on Home', async () => {
    const document = golden('security_auditor');
    serveDocument({ ...document, areas: document.areas.filter((area) => area.id === 'security') });
    const router = mountAdmin('/');
    // Security signals is the area's first item since ADR-0058 E5.3.
    await waitFor(() => expect(router.state.location.pathname).toBe('/security/signals'), { timeout: 10_000 });
    expect(screen.queryByTestId('admin-home')).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('counts each queue from the total of its own list', async () => {
    serveDocument(golden('super_admin'));
    mountAdmin('/');
    // Read from each queue's own count: a bare number also appears as a page count in the menu.
    const counts: Record<string, string> = {
      'app-requests': '5',
      'connector-requests': '2',
      // Pending grants plus grants whose callee changed: 3 + 4.
      'delegation-review': '7',
      // The overview's open high-severity count, the same one the Security page shows.
      'security-signals': '6',
    };
    for (const [queue, count] of Object.entries(counts)) {
      await waitFor(() => expect(screen.getByTestId(`admin-home-queue-count-${queue}`)).toHaveTextContent(count), { timeout: 10_000 });
    }
  }, testTimeout(30_000));

  it('says a count could not be read rather than showing zero', async () => {
    server.use(http.get('*/console/connector_requests', () => HttpResponse.json({ error: 'boom' }, { status: 500 })));
    serveDocument(golden('super_admin'));
    mountAdmin('/');
    expect(await screen.findByText('Could not be read', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(screen.getByTestId('admin-home-queue-count-connector-requests')).toHaveTextContent('Could not be read');
  }, testTimeout(30_000));

  it('does not show a queue the caller can read but not decide', async () => {
    const document = golden('super_admin');
    const readOnly: ConsoleDocument = {
      ...document,
      areas: document.areas.map((area) => ({
        ...area,
        items: area.items.map((entry) => (entry.id === 'connector-requests' ? { ...entry, level: 'read' } : entry)),
      })),
    };
    serveDocument(readOnly);
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(renderedQueues()).toEqual(['app-requests', 'delegation-review', 'security-signals', ...BREAK_GLASS_QUEUES]);
    // The page itself stays in its view: reading it is still open.
    expect(screen.getByTestId('admin-home-view-agents')).toHaveAttribute('data-pages', '7');
  }, testTimeout(30_000));

  // Issue 4616: the line "Some pages need another role" and "First steps".
  it('shows a Global administrator no missing-pages line and all five first steps', async () => {
    serveDocument(golden('super_admin'));
    mountAdmin('/');
    await screen.findByTestId('admin-home', undefined, { timeout: 10_000 });
    expect(screen.queryByTestId('admin-home-missing')).not.toBeInTheDocument();
    const steps = screen.getByTestId('admin-home-first-steps');
    expect(within(steps).getAllByRole('link').map((link) => link.textContent)).toEqual([
      'Set up e-mail',
      'Add a model provider',
      'Set a budget',
      'Invite a user',
      'Set branding',
    ]);
  }, testTimeout(30_000));

  it('tells an LLM manager what is missing, gives the Kill switch hint and the support contact, and links nothing to Access', async () => {
    serveDocument(golden('llm_manager'));
    mountAdmin('/');
    const line = await screen.findByTestId('admin-home-missing', undefined, { timeout: 10_000 });
    // 31 pages in the table, 9 open: the document lists 9 items, all of them pages.
    expect(line).toHaveAttribute('data-count', '22');
    expect(within(line).getByRole('heading', { name: 'Some pages need another role (22)' })).toBeInTheDocument();
    expect(within(line).getByTestId('admin-home-missing-agents')).toHaveTextContent('Kill switch');
    // Grouped by work view: the views an LLM manager holds pages in still list what is closed there.
    expect(within(line).getByTestId('admin-home-missing-security')).toHaveTextContent('Audit');
    expect(within(line).getByTestId('admin-home-missing-kill-switch')).toHaveTextContent(
      'To stop an agent, ask an administrator who can open Kill switch.',
    );
    expect(await within(line).findByRole('link', { name: 'Service desk: help@example.com' })).toBeInTheDocument();
    expect(within(line).queryByTestId('admin-access-link')).not.toBeInTheDocument();
    // Only the steps the roles open.
    const steps = within(screen.getByTestId('admin-home-first-steps')).getAllByRole('link');
    expect(steps.map((link) => link.textContent)).toEqual(['Add a model provider', 'Set a budget']);
  }, testTimeout(30_000));

  it('folds the list of missing pages until it is opened', async () => {
    serveDocument(golden('project_administrator'));
    mountAdmin('/');
    const toggle = await screen.findByTestId('admin-home-missing-toggle', undefined, { timeout: 10_000 });
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.getByTestId('admin-home-missing-list')).not.toBeVisible();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByTestId('admin-home-missing-list')).toBeVisible();
  }, testTimeout(30_000));

  it('links a caller whose roles open Access to it, and names no person', async () => {
    const document = golden('security_auditor');
    serveDocument(document);
    mountAdmin('/');
    const line = await screen.findByTestId('admin-home-missing', undefined, { timeout: 10_000 });
    const link = within(line).getByTestId('admin-access-link');
    expect(link).toHaveTextContent('Who holds admin roles');
    expect(link).toHaveAttribute('href', expect.stringContaining('/access?tab=administrators'));
    expect(within(line).queryByRole('link', { name: 'Service desk: help@example.com' })).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('hides the first steps for good when the person says so, for that person only', async () => {
    window.admin_ui_config = { user_id: '00000007-0000-4000-8001-000000000000' };
    serveDocument(golden('super_admin'));
    mountAdmin('/');
    fireEvent.click(await screen.findByTestId('admin-home-first-steps-hide', undefined, { timeout: 10_000 }));
    expect(screen.queryByTestId('admin-home-first-steps')).not.toBeInTheDocument();
    cleanup();
    serveDocument(golden('super_admin'));
    mountAdmin('/');
    await screen.findByTestId('admin-home', undefined, { timeout: 10_000 });
    expect(screen.queryByTestId('admin-home-first-steps')).not.toBeInTheDocument();
    // A second administrator on the same browser still sees the list.
    cleanup();
    window.admin_ui_config = { user_id: '00000008-0000-4000-8001-000000000000' };
    serveDocument(golden('super_admin'));
    mountAdmin('/');
    expect(await screen.findByTestId('admin-home-first-steps', undefined, { timeout: 10_000 })).toBeInTheDocument();
    delete window.admin_ui_config;
  }, testTimeout(30_000));

  it('shows no first step for a page the caller can only read', async () => {
    serveDocument(golden('security_auditor'));
    mountAdmin('/');
    await screen.findByTestId('admin-home', undefined, { timeout: 10_000 });
    expect(screen.queryByTestId('admin-home-first-steps')).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('shows the empty document the no-access page: the support contact, no administrator, no navigation', async () => {
    const requests: string[] = [];
    server.events.on('request:start', ({ request }) => requests.push(new URL(request.url).pathname));
    serveDocument(emptyDocument());
    mountAdmin('/');
    expect(await screen.findByTestId('admin-no-access', undefined, { timeout: 10_000 })).toBeInTheDocument();
    expect(screen.getByRole('heading', { level: 1, name: 'You have no administration access' })).toBeInTheDocument();
    const link = await screen.findByRole('link', { name: 'Service desk: help@example.com' });
    expect(link).toHaveAttribute('href', 'mailto:help@example.com');
    expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
    expect(screen.queryByTestId('admin-home')).not.toBeInTheDocument();
    // No administrator: the page reads no listing that names one.
    expect(requests.filter((path) => path.includes('/console/access/'))).toEqual([]);
    server.events.removeAllListeners();
  }, testTimeout(30_000));

  it('falls back to a fixed sentence when the deployment names no support contact', async () => {
    server.use(getGetClientDiscoveryMockHandler(discoveryWithContact('')));
    serveDocument(emptyDocument());
    mountAdmin('/');
    expect(await screen.findByTestId('admin-item-denied-contact', undefined, { timeout: 10_000 })).toHaveTextContent(
      'To ask for administration access, contact the people who manage this deployment.',
    );
  }, testTimeout(30_000));
});
