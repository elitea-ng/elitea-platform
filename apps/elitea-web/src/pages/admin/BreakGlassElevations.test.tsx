/**
 * Console › Security › Break-glass, what elevations left behind (ADR-0059
 * decision 5, "Review after use"; R3.11, issue 2542): the reviews that wait
 * for the caller, the history and its review links, each shown only to a
 * caller whose permissions the route behind it accepts.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import type { Elevation } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import type { AdminConsoleAction } from './api/adminConsoleApi';
import { serveConsoleLevel, serveConsoleLevelActions } from './__tests__/viewOnly';
import { createAdminRouter } from './router';
import { guid } from '@/test/guid';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const BASE = '*/api/v2/console/access';

function reviewed(id: string): Elevation {
  return {
    id: `0193a1c4-7a5e-7cc1-9a51-${String(id).padStart(12, '0')}`,
    state: 'review_pending',
    path: 'approved',
    level: 'admin',
    reason_code: 'incident',
    reason: 'The model provider is down.',
    ticket: null,
    duration_minutes: 60,
    person: { id: '00000012-0000-4000-8001-000000000000', name: 'Rui Responder', email: 'rui@example.com' },
    approver: null,
    denial_reason_code: null,
    requested_at: '2026-11-25T10:00:00Z',
    request_expires_at: null,
    decided_at: '2026-11-25T10:05:00Z',
    started_at: '2026-11-25T10:06:00Z',
    expires_at: '2026-11-25T11:06:00Z',
    ended_at: '2026-11-25T11:06:00Z',
    end_reason: 'expired',
    review_state: 'review_pending',
    time_left_seconds: 0,
  };
}

/** The break-glass item at write, with exactly `actions`. */
function permit(...actions: AdminConsoleAction[]): void {
  serveConsoleLevelActions('write', ['break-glass'], actions);
}

/** 25 reviews wait for the caller and 3 elevations are in the history; each request is recorded. */
function serveLedger(reads: string[]): void {
  server.use(
    http.get(`${BASE}/elevations`, ({ request }) => {
      const url = new URL(request.url);
      reads.push(url.search);
      if (url.searchParams.get('awaiting_review') === 'true') {
        const offset = Number(url.searchParams.get('offset') ?? 0);
        const rows = Array.from({ length: 25 }, (_, i) => reviewed(guid(i + 1))).slice(offset, offset + 20);
        return HttpResponse.json({ rows, total: 25 });
      }
      return HttpResponse.json({ rows: [reviewed('00000101-0000-4000-8001-000000000000'), reviewed('00000102-0000-4000-8001-000000000000'), reviewed('00000103-0000-4000-8001-000000000000')], total: 3 });
    }),
    http.get(`${BASE}/reverts`, () => HttpResponse.json({ rows: [], total: 0 })),
  );
}

async function mountBreakGlass(): Promise<void> {
  window.history.replaceState(null, '', '/console/security/break-glass');
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={createAdminRouter()} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  await screen.findByTestId('admin-nav', undefined, { timeout: 10_000 });
  await screen.findByRole('heading', { level: 1, name: 'Break-glass' }, { timeout: 10_000 });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example/api/v2' });
  serveConsoleLevel('write', 'break-glass');
});

afterEach(() => {
  resetGeneratedClient();
  server.events.removeAllListeners();
});

describe('the reviews waiting for the caller', () => {
  it('pages past the first twenty', async () => {
    const reads: string[] = [];
    serveLedger(reads);
    permit('break_glass_review', 'access_read');
    await mountBreakGlass();
    const queue = await screen.findByTestId('break-glass-review-queue', undefined, { timeout: 10_000 });
    expect(within(queue).getAllByTestId('break-glass-elevation')).toHaveLength(20);
    await userEvent.click(within(queue).getByRole('button', { name: 'Next' }));
    await waitFor(() =>
      expect(within(screen.getByTestId('break-glass-review-queue')).getAllByTestId('break-glass-elevation')).toHaveLength(5),
    );
    expect(reads).toContain('?awaiting_review=true&limit=20&offset=20');
  }, testTimeout(30_000));

  it('reads the queue but not the history for a reviewer without the permission of the elevation list', async () => {
    const reads: string[] = [];
    serveLedger(reads);
    permit('break_glass_review', 'break_glass_manage');
    await mountBreakGlass();
    // The review permission alone opens the caller's queue (issue 3191).
    const queue = await screen.findByTestId('break-glass-review-queue', undefined, { timeout: 10_000 });
    expect(within(queue).getAllByTestId('break-glass-elevation')).toHaveLength(20);
    expect(screen.queryByTestId('break-glass-elevations')).not.toBeInTheDocument();
    expect(reads.every((search) => search.includes('awaiting_review=true'))).toBe(true);
  }, testTimeout(30_000));

  it('reads the queue for a reviewer whose broader permission opens the elevation list', async () => {
    const reads: string[] = [];
    serveLedger(reads);
    permit('break_glass_review', 'access_read');
    await mountBreakGlass();
    expect(await screen.findByTestId('break-glass-review-queue', undefined, { timeout: 10_000 })).toBeInTheDocument();
  }, testTimeout(30_000));
});

describe('the history', () => {
  it('links no review for a caller who may not review', async () => {
    const reads: string[] = [];
    serveLedger(reads);
    permit('break_glass_manage', 'access_read');
    await mountBreakGlass();
    const history = await screen.findByTestId('break-glass-elevations', undefined, { timeout: 10_000 });
    expect(await within(history).findAllByTestId('break-glass-elevation')).toHaveLength(3);
    expect(within(history).queryByText('Open review')).not.toBeInTheDocument();
  }, testTimeout(30_000));

  it('links the review of an ended elevation for a reviewer', async () => {
    const reads: string[] = [];
    serveLedger(reads);
    permit('break_glass_review', 'access_read');
    await mountBreakGlass();
    const history = await screen.findByTestId('break-glass-elevations', undefined, { timeout: 10_000 });
    expect(await within(history).findAllByText('Open review')).toHaveLength(3);
  }, testTimeout(30_000));
});
