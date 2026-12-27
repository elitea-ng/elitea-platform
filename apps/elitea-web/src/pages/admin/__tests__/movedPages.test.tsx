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
    serveSections();
    await mountAdmin('/access');
    expect(await screen.findByTestId('admin-item-denied')).toHaveAttribute('data-item-id', 'access');
  }, testTimeout(30_000));
});

function section(id: string, title: string, level: 'read' | 'write' = 'write', extra: Record<string, unknown> = {}) {
  return { id, title, level, fields: [{ key: `${id}_key`, type: 'string', title: `${title} field` }], ...extra };
}

function serveSections(...sections: readonly unknown[]): void {
  server.use(
    http.get('*/admin/plugin_config_schemas/administration', () => HttpResponse.json({ sections })),
    http.get('*/admin/plugin_config_values/administration/:section', () => HttpResponse.json({ values: {} })),
  );
}

describe('the old Configuration addresses open the new place of the setting (issue 4788)', () => {
  const OLD = [
    ['/configuration#llm_proxy', '/admin/app/models/providers', ''],
    ['/configuration#session_policy', '/admin/app/access', '?tab=settings'],
    ['/configuration?section=entitlement_export', '/admin/app/access', '?tab=settings'],
    ['/configuration#guardrails', '/admin/app/agent-policies', ''],
    ['/configuration#mcp_servers', '/admin/app/toolkits/settings', ''],
    ['/configuration#web_search', '/admin/app/models/web-providers', ''],
    ['/configuration#circuit_breaker', '/admin/app/models/circuit-breaker', ''],
    ['/configuration#security_signals', '/admin/app/security/signals/settings', ''],
    ['/configuration#email', '/admin/app/email', ''],
    ['/configuration#auth', '/admin/app/identity-providers', ''],
  ] as const;

  for (const [from, pathname, search] of OLD) {
    it(`sends ${from} to ${pathname}${search}`, async () => {
      serveSections(section('resources', 'Resources'));
      await mountAdmin('/features');
      window.history.replaceState(null, '', `/admin/app${from}`);
      window.dispatchEvent(new PopStateEvent('popstate'));
      await vi.waitFor(() => expect(window.location.pathname).toBe(pathname));
      expect(window.location.search).toBe(search);
    }, testTimeout(30_000));
  }

  it('leaves an anchor of a setting that stays on Configuration where it is', async () => {
    serveSections(section('maintenance', 'Maintenance'));
    await mountAdmin('/configuration#maintenance');
    expect(await screen.findByTestId('admin-section-maintenance')).toBeInTheDocument();
    expect(window.location.pathname).toBe('/admin/app/configuration');
  }, testTimeout(30_000));
});

describe('Configuration links to no other page', () => {
  it('lists its few settings as names, with no card and no link', async () => {
    serveSections(
      section('auth', 'Authentication', 'write', { managed_surface: 'identity_providers' }),
      section('email', 'E-mail', 'write', { managed_surface: 'email' }),
      section('branding', 'Branding'),
      section('guardrails', 'Guardrails'),
      section('maintenance', 'Maintenance'),
      section('analytics', 'Analytics'),
    );
    await mountAdmin('/configuration');
    const nav = await screen.findByRole('navigation', { name: 'Configuration sections' });
    expect(within(nav).getAllByRole('button').map((row) => row.textContent)).toEqual(['Maintenance', 'Analytics']);
    expect(within(nav).queryAllByRole('link')).toHaveLength(0);
    expect(screen.queryByTestId('admin-configuration-moved')).toBeNull();
    expect(screen.queryByTestId('admin-configuration-agent-rules-note')).toBeNull();
  }, testTimeout(30_000));
});

describe('a holder of the permission of one setting alone', () => {
  beforeEach(() => {
    server.use(http.get('*/admin/console', () => HttpResponse.json(golden('console/identity_settings.golden.json'))));
  });

  it('reaches the session policy on Access, with the Settings tab alone', async () => {
    serveSections(section('session_policy', 'Session Policy'));
    await mountAdmin('/access?tab=settings');
    expect(await screen.findByTestId('admin-section-session_policy')).toBeInTheDocument();
    expect(screen.getByTestId('admin-access-tab-settings')).toHaveAttribute('aria-selected', 'true');
    expect(screen.queryByTestId('admin-access-tab-roles')).toBeNull();
    expect(screen.getByTestId('admin-nav-item-access')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('is still refused Access when the server lists no setting of it', async () => {
    serveSections(section('maintenance', 'Maintenance'));
    await mountAdmin('/access');
    expect(await screen.findByTestId('admin-item-denied')).toHaveAttribute('data-item-id', 'access');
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
