/**
 * The Security area's routes (ADR-0059 R3.12 and R3.17, issues 2543 and 2621),
 * through the REAL admin router: `/audit` and `/retention` keep their paths,
 * the access history opens at its own, and a typed URL whose item the
 * capability document does not open is refused.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import { render, screen } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { createAdminRouter } from '../router';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const GOLDEN = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata/console');

function serveRole(role: string): void {
  const document = JSON.parse(readFileSync(join(GOLDEN, `${role}.golden.json`), 'utf8')) as Record<string, unknown>;
  server.use(http.get('*/console/capabilities', () => HttpResponse.json(document)));
}

function mountAdmin(path: string): void {
  window.history.replaceState(null, '', `/console${path}`);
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
}

async function expectPage(heading: string): Promise<void> {
  expect(await screen.findByRole('heading', { level: 1, name: heading }, { timeout: 15_000 })).toBeInTheDocument();
  expect(screen.queryByTestId('admin-item-denied')).not.toBeInTheDocument();
}

beforeEach(() => configureGeneratedClient({ baseUrl: 'https://elitea.example' }));

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the Security area routes', () => {
  for (const [path, heading, item] of [
    ['/audit', 'Audit Trail', 'audit-trail'],
    ['/retention', 'Data retention', 'data-retention'],
    // Access history is a tab of the Audit item (issue 4200).
    ['/security/access-history', 'Access history', 'audit-trail'],
  ] as const) {
    it(
      `opens ${path} under the Security area`,
      async () => {
        serveRole('super_admin');
        mountAdmin(path);
        await expectPage(heading);
        expect(await screen.findByTestId(`admin-nav-item-${item}`)).toHaveAttribute('aria-current', 'page');
      },
      testTimeout(30_000),
    );
  }

  it(
    'opens the access history to the security auditor',
    async () => {
      serveRole('security_auditor');
      mountAdmin('/security/access-history');
      await expectPage('Access history');
    },
    testTimeout(30_000),
  );

  it(
    'refuses the security auditor a typed /retention',
    async () => {
      serveRole('security_auditor');
      mountAdmin('/retention');
      expect(await screen.findByTestId('admin-item-denied', undefined, { timeout: 15_000 })).toHaveAttribute(
        'data-item-id',
        'data-retention',
      );
    },
    testTimeout(30_000),
  );

  it(
    'refuses a typed access history URL to a role the document does not open it to',
    async () => {
      serveRole('llm_manager');
      mountAdmin('/security/access-history');
      expect(await screen.findByTestId('admin-item-denied', undefined, { timeout: 15_000 })).toHaveAttribute(
        'data-item-id',
        'access-history',
      );
    },
    testTimeout(30_000),
  );
});
