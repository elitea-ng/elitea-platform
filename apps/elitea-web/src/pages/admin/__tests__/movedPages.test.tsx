/**
 * The People and access and Platform pages of R3.6 (issue 2537) and the
 * Access page of R3.9a (issue 2540), mounted through the REAL admin router:
 * each route renders its page, the old Configuration sections lead to the
 * pages their editors moved to, and Access lists the role definitions.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { createAdminRouter } from '../router';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const GO_TESTDATA = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata');

function golden(path: string): Record<string, unknown> {
  return JSON.parse(readFileSync(join(GO_TESTDATA, path), 'utf8')) as Record<string, unknown>;
}

/** The super_admin document with `itemIds` left out, as for a role that does not open them. */
function withoutItems(...itemIds: readonly string[]): Record<string, unknown> {
  const document = golden('console/super_admin.golden.json') as { areas: { items: { id: string }[] }[] };
  const areas = document.areas.map((area) => ({
    ...area,
    items: area.items.filter((entry) => !itemIds.includes(entry.id)),
  }));
  return { ...document, areas };
}

interface AdminUiConfigWindow {
  admin_ui_config?: { user_name?: string };
}

async function mountAdmin(path: string): Promise<void> {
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
  await screen.findByTestId('admin-nav');
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  (window as unknown as AdminUiConfigWindow).admin_ui_config = { user_name: 'ops@example.com' };
  server.use(
    http.get('*/admin/console', () => HttpResponse.json(golden('console/super_admin.golden.json'))),
    http.get('*/admin/access/role-definitions', () =>
      HttpResponse.json(golden('role-definitions/builtin-roles.golden.json')),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
  delete (window as unknown as AdminUiConfigWindow).admin_ui_config;
});

describe('the pages of People and access and Platform', () => {
  const PAGES = [
    ['/access', 'admin-access-page', 'access'],
    ['/identity-providers', 'admin-identity-providers-page', 'identity-providers'],
    ['/scim', 'admin-scim-page', 'scim'],
    ['/client-applications', 'admin-client-applications-page', 'client-applications'],
  ] as const;

  for (const [path, page, item] of PAGES) {
    it(`renders ${path} as its own page, with its item active`, async () => {
      await mountAdmin(path);
      expect(await screen.findByTestId(page)).toBeInTheDocument();
      expect(screen.getByTestId(`admin-nav-item-${item}`)).toHaveAttribute('aria-current', 'page');
    }, testTimeout(30_000));
  }

  it('offers both client registries as tabs of Client applications', async () => {
    const user = userEvent.setup();
    await mountAdmin('/client-applications');
    await screen.findByTestId('admin-client-applications-page');
    expect(screen.getByTestId('admin-client-applications-tab-native')).toHaveAttribute('aria-selected', 'true');
    await user.click(screen.getByTestId('admin-client-applications-tab-microsoft'));
    expect(screen.getByTestId('admin-client-applications-tab-microsoft')).toHaveAttribute('aria-selected', 'true');
  }, testTimeout(30_000));
});

describe('a holder of identity.sso.settings.manage alone', () => {
  beforeEach(() => {
    server.use(http.get('*/admin/console', () => HttpResponse.json(golden('console/identity_settings.golden.json'))));
  });

  it('reaches Identity providers and SCIM, and no other page of People and projects', async () => {
    await mountAdmin('/identity-providers');
    const area = await screen.findByTestId('admin-nav-view-pages-people_projects');
    const items = within(area)
      .getAllByTestId(/^admin-nav-item-/)
      .map((link) => link.getAttribute('data-testid'));
    expect(items).toEqual(['admin-nav-item-identity-providers', 'admin-nav-item-scim']);
    // One view only: no switcher.
    expect(screen.queryByTestId('admin-nav-views')).toBeNull();
    expect(await screen.findByTestId('admin-identity-providers-page')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('is refused Access by its address', async () => {
    await mountAdmin('/access');
    expect(await screen.findByTestId('admin-item-denied')).toHaveAttribute('data-item-id', 'access');
  }, testTimeout(30_000));
});

describe('the Configuration sections whose editors moved', () => {
  function serveSections(): void {
    server.use(
      http.get('*/admin/plugin_config_schemas/administration', () =>
        HttpResponse.json({
          sections: [
            {
              id: 'auth',
              title: 'Authentication',
              managed_surface: 'identity_providers',
              unavailable_reason: 'managed elsewhere',
              fields: [],
            },
            {
              id: 'native_clients',
              title: 'Native clients',
              managed_surface: 'native_clients',
              unavailable_reason: 'managed elsewhere',
              fields: [],
            },
          ],
        }),
      ),
    );
  }

  it('points a moved section at its page instead of rendering the editor', async () => {
    serveSections();
    await mountAdmin('/configuration');

    const moved = await screen.findByTestId('admin-configuration-moved');
    expect(moved).toHaveTextContent('Identity providers');
    expect(screen.queryByTestId('admin-identity-providers-add')).toBeNull();
    expect(screen.queryByText('Not available here')).toBeNull();
  }, testTimeout(30_000));

  it('opens the page from the card and from the section row, the old anchors', async () => {
    const user = userEvent.setup();
    serveSections();
    await mountAdmin('/configuration');

    await user.click(await screen.findByTestId('admin-configuration-moved-link'));
    await vi.waitFor(() => expect(window.location.pathname).toBe('/admin/app/identity-providers'));
    expect(await screen.findByTestId('admin-identity-providers-page')).toBeInTheDocument();

    await user.click(screen.getByTestId('admin-nav-view-platform'));
    await user.click(await screen.findByTestId('admin-nav-item-configuration'));
    const sections = await screen.findByRole('navigation', { name: 'Configuration sections' });
    await user.click(await within(sections).findByText('Native clients'));
    await vi.waitFor(() => expect(window.location.pathname).toBe('/admin/app/client-applications'));
  }, testTimeout(30_000));

  // Configuration mounts no editor for a surface that has a page of its own
  // (R4.9, issue 2623): each one's row and card point to that page.
  for (const [surface, page] of [
    ['llm_proxy', 'Providers and models'],
    ['identity_providers', 'Identity providers'],
    ['native_clients', 'Client applications'],
    ['microsoft_apps', 'Client applications'],
    ['llm_governance', 'Model limits and rules'],
    ['service_descriptors', 'Service Descriptors'],
    ['email', 'E-mail'],
  ] as const) {
    it(`mounts no editor for ${surface}, only the card to ${page}`, async () => {
      server.use(
        http.get('*/admin/plugin_config_schemas/administration', () =>
          HttpResponse.json({
            sections: [{ id: surface, title: surface, managed_surface: surface, unavailable_reason: 'elsewhere', fields: [] }],
          }),
        ),
      );
      await mountAdmin('/configuration');

      expect(await screen.findByTestId('admin-configuration-moved')).toHaveTextContent(page);
      expect(screen.queryByTestId('llm-proxy-tabs')).toBeNull();
      expect(screen.queryByTestId('admin-email-loading')).toBeNull();
      expect(screen.queryByTestId('admin-configuration-unavailable')).toBeNull();
    }, testTimeout(30_000));
  }

  // Branding declares no managed surface (its section is live), so its row is
  // keyed on the section id: the same card, no second editor (#4201).
  it('mounts no editor for branding, only the card to Branding', async () => {
    server.use(
      http.get('*/admin/plugin_config_schemas/administration', () =>
        HttpResponse.json({
          sections: [{ id: 'branding', title: 'Branding', fields: [{ key: 'brand_hue', type: 'integer', title: 'Hue' }] }],
        }),
      ),
    );
    await mountAdmin('/configuration');

    expect(await screen.findByTestId('admin-configuration-moved')).toHaveTextContent('Branding');
    expect(screen.queryByLabelText('Hue')).toBeNull();
  }, testTimeout(30_000));

  // Issue 4200: the break-glass policy has one editor, on Security > Break-glass.
  it('keeps the break-glass row, as a card and a link to the Break-glass page, and mounts no form', async () => {
    server.use(
      http.get('*/admin/plugin_config_schemas/administration', () =>
        HttpResponse.json({
          sections: [
            {
              id: 'break_glass',
              title: 'Break-glass',
              fields: [{ key: 'break_glass_approval_required', type: 'boolean', title: 'Approval Required', section: 'break_glass' }],
            },
          ],
        }),
      ),
    );
    await mountAdmin('/configuration');

    expect(await screen.findByTestId('admin-configuration-moved')).toHaveTextContent('Break-glass');
    expect(screen.queryByRole('switch', { name: /Approval Required/ })).toBeNull();
    const sections = screen.getByRole('navigation', { name: 'Configuration sections' });
    await vi.waitFor(() =>
      expect(within(sections).getByRole('link', { name: /Break-glass/ })).toHaveAttribute('href', '/admin/app/security/break-glass'),
    );
  }, testTimeout(30_000));

  // The same for the two page-backed sections: a document without the page's
  // item leaves the row a plain row and the card says why.
  for (const [surface, item, page] of [
    ['llm_governance', 'llm-governance', 'Model limits and rules'],
    ['service_descriptors', 'service-descriptors', 'Service Descriptors'],
  ] as const) {
    it(`does not link a caller to ${page} when its roles do not open it`, async () => {
      server.use(
        http.get('*/admin/plugin_config_schemas/administration', () =>
          HttpResponse.json({
            sections: [{ id: surface, title: page, managed_surface: surface, unavailable_reason: 'elsewhere', fields: [] }],
          }),
        ),
        http.get('*/admin/console', () => HttpResponse.json(withoutItems(item))),
      );
      await mountAdmin('/configuration');

      expect(await screen.findByTestId('admin-configuration-moved-closed')).toHaveTextContent(page);
      const sections = screen.getByRole('navigation', { name: 'Configuration sections' });
      expect(within(sections).queryByRole('link', { name: new RegExp(page) })).toBeNull();
    }, testTimeout(30_000));
  }

  // A caller whose document opens Configuration but not Identity providers:
  // the row stays a plain row, and the card says why.
  it('does not link a caller to a page its roles do not open', async () => {
    serveSections();
    server.use(http.get('*/admin/console', () => HttpResponse.json(withoutItems('identity-providers', 'identity-trust'))));
    await mountAdmin('/configuration');

    expect(await screen.findByTestId('admin-configuration-moved-closed')).toHaveTextContent('Identity providers');
    expect(screen.getByTestId('admin-configuration-moved-link')).not.toBeVisible();
    const sections = screen.getByRole('navigation', { name: 'Configuration sections' });
    expect(within(sections).queryByRole('link', { name: /Authentication/ })).toBeNull();
    expect(within(sections).getByRole('button', { name: /Authentication/ })).toBeInTheDocument();
  }, testTimeout(30_000));
});

describe('Access', () => {
  it('opens on the Administrators tab, with the role definitions one tab away', async () => {
    const user = userEvent.setup();
    server.use(http.get('*/admin/access/roles', () => HttpResponse.json({ total: 0, rows: [] })));
    await mountAdmin('/access');

    expect(await screen.findByTestId('admin-access-holders-empty')).toBeInTheDocument();
    await user.click(screen.getByTestId('admin-access-tab-roles'));
    const admin = await screen.findByTestId('admin-access-role-admin');
    expect(within(admin).getByText('Platform administrator')).toBeInTheDocument();
    expect(screen.getByTestId('admin-access-assignable-admin')).toHaveAttribute('data-assignable', 'true');
    expect(screen.getByTestId('admin-access-assignable-system')).toHaveAttribute('data-assignable', 'false');
  }, testTimeout(30_000));

  it('is view only for the security auditor, whose document opens Access at read', async () => {
    server.use(http.get('*/admin/console', () => HttpResponse.json(golden('console/security_auditor.golden.json'))));
    await mountAdmin('/access?tab=roles');
    expect(await screen.findByTestId('admin-view-only')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId('admin-access-role-admin')).toBeInTheDocument());
  }, testTimeout(30_000));

  // `/roles` was the matrix page; it opens the Matrix tab of Access (R3.9b, issue 2615).
  it('opens the Matrix tab from the old /roles address', async () => {
    const document = golden('console/super_admin.golden.json');
    server.use(
      http.get('*/admin/console', () =>
        HttpResponse.json({ ...document, actions: ['access_read', 'access_review_export', 'role_permissions_view'] }),
      ),
    );
    server.use(
      http.get('*/admin/permissions/administration/administration', () =>
        HttpResponse.json({ total: 1, rows: [{ name: 'models.alpha.view', admin: true }] }),
      ),
    );
    await mountAdmin('/roles');
    await vi.waitFor(() => expect(`${window.location.pathname}${window.location.search}`).toBe('/admin/app/access?tab=matrix'));
    expect(await screen.findByTestId('admin-roles-matrix')).toBeInTheDocument();
    expect(screen.getByTestId('admin-access-tab-matrix')).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByTestId('admin-nav-item-access')).toHaveAttribute('aria-current', 'page');
  }, testTimeout(30_000));
});
