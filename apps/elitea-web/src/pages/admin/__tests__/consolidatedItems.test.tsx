/**
 * The consolidated console items (issue 4200), through the REAL admin router:
 * Credentials (the inventory and the permission trimming) and Audit (the
 * audit trail and the access history) are one nav item each with a tab per
 * page. Every tab keeps its old URL, and keeps its own gate: a caller whose
 * document opens one tab sees that tab only.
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

interface Doc {
  areas: { id: string; items: { id: string; label_key: string; level: string }[] }[];
  [key: string]: unknown;
}

/** The super_admin document cut down to the items `keep` names, so one persona holds exactly those. */
function serveOnly(keep: readonly string[]): void {
  const document = JSON.parse(readFileSync(join(GOLDEN, 'super_admin.golden.json'), 'utf8')) as Doc;
  const areas = document.areas
    .map((area) => ({ ...area, items: area.items.filter((entry) => keep.includes(entry.id)) }))
    .filter((area) => area.items.length > 0);
  server.use(http.get('*/console/capabilities', () => HttpResponse.json({ ...document, areas })));
}

function mountAdmin(path: string): void {
  window.history.replaceState(null, '', `/console${path}`);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={createAdminRouter()} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => configureGeneratedClient({ baseUrl: 'https://elitea.example' }));
afterEach(() => resetGeneratedClient());

const STRIPS = [
  { name: 'Credentials', strip: 'credentials', first: ['/credential-inventory', 'inventory', 'credential-inventory'], second: ['/permission-trimming', 'trimming', 'permission-trimming'], navItem: 'credential-inventory' },
  { name: 'Audit', strip: 'audit', first: ['/audit', 'trail', 'audit-trail'], second: ['/security/access-history', 'history', 'access-history'], navItem: 'audit-trail' },
] as const;

for (const { name, strip, first, second, navItem } of STRIPS) {
  describe(`${name} (issue 4200)`, () => {
    for (const [path, key] of [first, second]) {
      it(
        `opens ${path} as a tab of one item, with both tabs for a caller who holds both`,
        async () => {
          serveOnly([first[2], second[2]]);
          mountAdmin(path);
          const tab = await screen.findByTestId(`admin-${strip}-tab-${key}`, undefined, { timeout: 15_000 });
          expect(tab).toHaveAttribute('aria-selected', 'true');
          expect(screen.getByTestId(`admin-${strip}-tab-${first[1]}`)).toBeInTheDocument();
          expect(screen.getByTestId(`admin-${strip}-tab-${second[1]}`)).toBeInTheDocument();
          expect(screen.getByTestId(`admin-nav-item-${navItem}`)).toHaveAttribute('aria-current', 'page');
          expect(screen.queryByTestId(`admin-nav-item-${second[2]}`)).toBeNull();
          expect(screen.queryByTestId('admin-item-denied')).toBeNull();
        },
        testTimeout(30_000),
      );
    }

    it(
      `shows a holder of the first page's permission that tab only, and refuses the other URL`,
      async () => {
        serveOnly([first[2]]);
        mountAdmin(first[0]);
        await screen.findByTestId(`admin-${strip}-tab-${first[1]}`, undefined, { timeout: 15_000 });
        expect(screen.queryByTestId(`admin-${strip}-tab-${second[1]}`)).toBeNull();
        expect(screen.queryByTestId('admin-item-denied')).toBeNull();
        expect(screen.getByTestId(`admin-nav-item-${navItem}`)).toHaveAttribute('href', `/console${first[0]}`);
      },
      testTimeout(30_000),
    );

    it(
      `refuses the first URL to a holder of the second page's permission alone, and links the item to its tab`,
      async () => {
        serveOnly([second[2]]);
        mountAdmin(first[0]);
        expect(await screen.findByTestId('admin-item-denied', undefined, { timeout: 15_000 })).toHaveAttribute(
          'data-item-id',
          first[2],
        );
        // The nav link goes to the tab this caller may open, never to a denied page.
        expect(screen.getByTestId(`admin-nav-item-${navItem}`)).toHaveAttribute('href', `/console${second[0]}`);
      },
      testTimeout(30_000),
    );

    it(
      `opens the second URL for a holder of the second page's permission alone`,
      async () => {
        serveOnly([second[2]]);
        mountAdmin(second[0]);
        await screen.findByTestId(`admin-${strip}-tab-${second[1]}`, undefined, { timeout: 15_000 });
        expect(screen.queryByTestId(`admin-${strip}-tab-${first[1]}`)).toBeNull();
        expect(screen.queryByTestId('admin-item-denied')).toBeNull();
      },
      testTimeout(30_000),
    );
  });
}

/**
 * The governed agent records (issue 4133) are tabs of the Agent registry
 * item, under its gate: the same built-in roles hold the registry and the
 * agent identity permissions.
 */
describe('Agent registry (issue 4133)', () => {
  const PAGES = [
    ['/agent-governance', 'overview', 'Overview'],
    ['/agent-identities', 'identities', 'Agent identities'],
    ['/credential-grants', 'grants', 'Grants'],
    ['/agent-mandates', 'mandates', 'Mandates'],
  ] as const;

  it.each(PAGES)(
    'opens %s as a tab of the item',
    async (path, key, heading) => {
      server.use(
        http.get('*/console/agent_identities', () => HttpResponse.json({ rows: [] })),
        http.get('*/console/mandates', () => HttpResponse.json({ rows: [] })),
      );
      serveOnly(['agent-registry']);
      mountAdmin(path);
      expect(await screen.findByRole('heading', { level: 1, name: heading }, { timeout: 15_000 })).toBeInTheDocument();
      expect(screen.getByTestId(`admin-agents-tab-${key}`)).toHaveAttribute('aria-selected', 'true');
      expect(screen.getByTestId('admin-agents-tab-registry')).toBeInTheDocument();
      expect(screen.getByTestId('admin-nav-item-agent-registry')).toHaveAttribute('aria-current', 'page');
    },
    testTimeout(30_000),
  );

  it.each(PAGES)(
    'refuses %s to a caller whose document does not open the item',
    async (path) => {
      serveOnly(['kill-switch']);
      mountAdmin(path);
      expect(await screen.findByTestId('admin-item-denied', undefined, { timeout: 15_000 })).toHaveAttribute('data-item-id', 'agent-registry');
    },
    testTimeout(30_000),
  );
});
