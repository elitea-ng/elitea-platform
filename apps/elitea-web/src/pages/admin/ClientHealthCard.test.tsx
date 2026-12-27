/**
 * The Client health card (ADR-0058 E9.12, issue 2704): the counts per kind,
 * the top errors and the versions from the contract example, through the
 * REAL admin router; the empty state of each reason ("forbidden", "off by
 * default", "quiet"); a failed read; and NO request to the route for a
 * caller the console document does not open the Security signals item for
 * (the network log is asserted), nor while the document is unknown.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetClientHealthMockHandler, getGetClientHealthResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { ClientHealth } from '@/shared/api/generated/model';
import { resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { CLIENT_HEALTH_EXAMPLE } from '../../../e2e/fixtures/securitySignalsExample';
import { mountAdmin, setUpAccess } from './__tests__/accessHarness';
import { ClientHealthCard } from './ClientHealthCard';
import { quietReason } from './clientHealthModel';

const ROUTE = '/console/security_signals/client_health';

/** The client health requests MSW saw. */
function countHealthRequests(): { readonly count: () => number } {
  let seen = 0;
  server.events.on('request:start', ({ request }) => {
    if (new URL(request.url).pathname.endsWith(ROUTE)) seen += 1;
  });
  return { count: () => seen };
}

/** The contract example with every kind quiet, under `policies`. */
function emptyWindow(policies: Readonly<Record<string, string>>): ClientHealth {
  const example = getGetClientHealthResponseMock();
  return {
    ...example,
    oldest_at: null,
    newest_at: null,
    reports: 0,
    reporting_users: 0,
    kinds: example.kinds.map((kind) => ({ ...kind, policy: policies[kind.kind] ?? kind.policy, reports: 0, reporting_users: 0 })),
    versions: [],
    hours: example.hours.map((hour) => ({ ...hour, web: 0, desktop: 0, mobile: 0 })),
    top_errors: [],
  };
}

async function openOverview(): Promise<HTMLElement> {
  await mountAdmin('/security/signals');
  await screen.findByTestId('security-overview', undefined, { timeout: 15_000 });
  return screen.findByTestId('client-health-card', undefined, { timeout: 15_000 });
}

const GO_TESTDATA = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata');

/** The global administrator's console document without the Security signals item. */
function consoleWithoutSignals(): Record<string, unknown> {
  const doc = JSON.parse(readFileSync(join(GO_TESTDATA, 'console/super_admin.golden.json'), 'utf8')) as {
    areas: { id: string; items: { id: string }[] }[];
  };
  return {
    ...doc,
    areas: doc.areas.map((area) => ({ ...area, items: area.items.filter((item) => item.id !== 'security-signals') })),
  };
}

/** The card alone, with the console document `consoleBody` answers. */
function renderCard(): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={buildEliteaTheme(DEFAULT_BRAND_PACK)} defaultMode={DEFAULT_COLOR_SCHEME}>
        <ClientHealthCard />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  setUpAccess();
});

afterEach(() => {
  server.events.removeAllListeners();
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the Client health card', () => {
  it('serves the visual spec the contract example', () => {
    expect(CLIENT_HEALTH_EXAMPLE).toEqual(getGetClientHealthResponseMock());
  });

  it('renders the counts per kind, the top errors and the versions', async () => {
    const requests = countHealthRequests();
    const card = await openOverview();
    const web = await within(card).findByTestId('client-health-kind-web');
    expect(web).toHaveAttribute('data-count', '5');
    expect(web).toHaveTextContent('On by default');
    expect(web).toHaveTextContent('People who reported: 2');
    expect(within(card).getByTestId('client-health-kind-mobile')).toHaveAttribute('data-count', '1');
    expect(within(card).getByTestId('client-health-quiet-desktop')).toHaveAttribute('data-reason', 'forbidden');
    expect(within(card).getByTestId('client-health-last-day')).toHaveTextContent('Reports in the last 24 hours: 6');
    expect(within(card).getByTestId('client-health-window')).toHaveTextContent('Reports in the window: 6. People who reported: 3.');
    const errors = within(within(card).getByTestId('client-health-top-errors')).getAllByTestId('client-health-error');
    expect(errors).toHaveLength(3);
    expect(errors[0]).toHaveTextContent('TypeError');
    expect(errors[0]).toHaveTextContent('/agents/:id');
    expect(errors[0]).toHaveTextContent('4f1c9a2e7b3d4c5e8f9a0b1c2d3e4f5a');
    expect(errors[1]).toHaveTextContent('ChunkLoadError');
    expect(within(card).getByTestId('client-health-versions')).toHaveTextContent('1.42.0');
    expect(within(card).getByTestId('client-health-sparkline-table')).toBeInTheDocument();
    expect(requests.count()).toBe(1);
  }, testTimeout(30_000));

  const EMPTY_STATES = [
    ['forbidden', 'forbidden', 'reporting is forbidden'],
    ['default_off', 'off_by_default', 'off by default'],
    ['default_on', 'quiet', 'no client reported an error'],
  ] as const;
  for (const [policy, reason, words] of EMPTY_STATES) {
    it(`says why a kind has no report: ${reason}`, async () => {
      server.use(getGetClientHealthMockHandler(emptyWindow({ web: policy, desktop: policy, mobile: policy })));
      const card = await openOverview();
      const quiet = await within(card).findByTestId('client-health-quiet-web');
      expect(quiet).toHaveAttribute('data-reason', reason);
      expect(quiet).toHaveTextContent(words);
      expect(within(card).getByTestId('client-health-window')).toHaveTextContent('The window holds no report.');
      expect(within(card).queryByTestId('client-health-top-errors')).toBeNull();
    }, testTimeout(30_000));
  }

  it('says the reports could not be read, never that there are none', async () => {
    server.use(http.get(`*${ROUTE}`, () => HttpResponse.json({ error: 'down' }, { status: 503 })));
    const card = await openOverview();
    expect(await within(card).findByTestId('client-health-error-state')).toBeInTheDocument();
    expect(within(card).queryByTestId('client-health-kinds')).toBeNull();
  }, testTimeout(30_000));

  it('shows no card, and no error, when the server refuses the read', async () => {
    const requests = countHealthRequests();
    server.use(http.get(`*${ROUTE}`, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })));
    await mountAdmin('/security/signals');
    await screen.findByTestId('security-posture-entries', undefined, { timeout: 15_000 });
    await expect.poll(() => requests.count()).toBe(1);
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByTestId('client-health-card')).toBeNull();
    expect(screen.queryByTestId('client-health-error-state')).toBeNull();
  }, testTimeout(30_000));

  it('sends no request and shows no card for a caller without the Security signals item', async () => {
    const requests = countHealthRequests();
    let consoleReads = 0;
    server.use(
      http.get('*/console/capabilities', () => {
        consoleReads += 1;
        return HttpResponse.json(consoleWithoutSignals());
      }),
    );
    renderCard();
    await expect.poll(() => consoleReads).toBeGreaterThan(0);
    // Let the document settle and any request that would follow it start.
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByTestId('client-health-card')).toBeNull();
    expect(requests.count()).toBe(0);
  }, testTimeout(30_000));

  it('sends no request while the console document is unknown', async () => {
    const requests = countHealthRequests();
    server.use(http.get('*/console/capabilities', () => HttpResponse.json({ error: 'down' }, { status: 503 })));
    renderCard();
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByTestId('client-health-card')).toBeNull();
    expect(requests.count()).toBe(0);
  }, testTimeout(30_000));
});

describe('quietReason', () => {
  it.each([
    ['forbidden', 'forbidden'],
    ['default_off', 'off_by_default'],
    ['default_on', 'quiet'],
    ['required', 'quiet'],
    ['unknown', 'unknown'],
    ['a_later_policy', 'unknown'],
  ])('%s -> %s', (policy, reason) => {
    expect(quietReason(policy)).toBe(reason);
  });
});
