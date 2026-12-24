/**
 * The work-view switcher and the pinned Kill switch link of the admin menu
 * (`./AdminNavViews.tsx`, `./AdminNavKillSwitch.tsx`), on the real router and
 * the golden capability documents of the built-in roles.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { RouterProvider } from '@tanstack/react-router';
import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  getGetAdminConsoleDocumentMockHandler,
  type getGetAdminConsoleDocumentResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { installWebStorageShim } from '../../test/webstorage';
import { useAdminNavCollapsedStore } from './adminNavCollapsed';
import { rememberWorkView } from './adminWorkViewMemory';
import { createAdminRouter } from './router';

installWebStorageShim();

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const GOLDEN_DIR = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata/console');

type ConsoleDocument = ReturnType<typeof getGetAdminConsoleDocumentResponseMock>;

function serve(role: string): void {
  const document = JSON.parse(readFileSync(join(GOLDEN_DIR, `${role}.golden.json`), 'utf8')) as ConsoleDocument;
  server.use(getGetAdminConsoleDocumentMockHandler(document));
}

async function mount(path: string): Promise<void> {
  window.history.replaceState(null, '', `/admin/app${path}`);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={createAdminRouter()} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  await screen.findByTestId('admin-nav');
}

const view = (id: string) => screen.getByTestId(`admin-nav-view-${id}`);
/** The view rows marked current. */
const currentView = () =>
  within(screen.getByTestId('admin-nav-views'))
    .getAllByRole('link')
    .filter((link) => link.getAttribute('aria-current') === 'true')
    .map((link) => link.getAttribute('data-testid')!.replace('admin-nav-view-', ''));

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  useAdminNavCollapsedStore.setState({ collapsed: false });
  serve('super_admin');
});

afterEach(() => {
  cleanup();
  resetGeneratedClient();
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe('the view comes from the address', () => {
  it('shows the menu of the page in the address, whatever was used last', async () => {
    rememberWorkView('agents');
    await mount('/audit');
    expect(currentView()).toEqual(['security']);
    expect(screen.getByTestId('admin-nav-view-pages-security')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav-item-toolkits')).toBeNull();
  }, testTimeout(30_000));

  it('shows the view used last where the address gives none (Home)', async () => {
    rememberWorkView('agents');
    await mount('/');
    expect(currentView()).toEqual(['agents']);
    expect(await screen.findByTestId('admin-home')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('remembers the view of the page that was open', async () => {
    await mount('/secrets');
    await userEvent.click(screen.getByTestId('admin-nav-item-home'));
    expect(await screen.findByTestId('admin-home')).toBeInTheDocument();
    expect(currentView()).toEqual(['platform']);
  }, testTimeout(30_000));

  it('opens in the first view with a page the person can change, with nothing remembered', async () => {
    serve('llm_manager');
    await mount('/');
    // Projects is read-only for this role; its model pages are not.
    expect(currentView()).toEqual(['models_spend']);
  }, testTimeout(30_000));
});

describe('choosing a view', () => {
  it('opens the last page the person had there in this session, else its first page', async () => {
    await mount('/secrets');
    const opens = (path: string) => vi.waitFor(() => expect(window.location.pathname).toBe(`/admin/app${path}`));
    await userEvent.click(view('models_spend'));
    await opens('/models/providers');
    await userEvent.click(await screen.findByTestId('admin-nav-item-usage'));
    await opens('/models/usage');
    await userEvent.click(view('platform'));
    await opens('/secrets');
    await userEvent.click(view('models_spend'));
    await opens('/models/usage');
    await vi.waitFor(() => expect(currentView()).toEqual(['models_spend']));
  }, testTimeout(30_000));

  it('keeps focus on the chosen view when the keyboard opens it', async () => {
    await mount('/users');
    const target = view('agents');
    target.focus();
    await userEvent.keyboard('{Enter}');
    await vi.waitFor(() => expect(window.location.pathname).toBe('/admin/app/agent-registry'));
    expect(document.activeElement).toBe(view('agents'));
  }, testTimeout(30_000));

  it('shows each view with its number of pages, and tags the pages that can only be read', async () => {
    serve('security_auditor');
    await mount('/audit');
    expect(within(view('security')).getByTestId('admin-nav-count-view-security')).toHaveTextContent('3');
    expect(within(view('people_projects')).getByTestId('admin-nav-count-view-people_projects')).toHaveTextContent('1');
    // The name is the row's own text with the count spelled out, never a label beside it.
    expect(view('security')).toHaveAccessibleName('Security 3 pages');
    expect(view('security')).not.toHaveAttribute('aria-label');
    // Nobody can change the audit trail, so it carries no tag.
    expect(screen.queryByTestId('admin-nav-tag-item-audit-trail')).toBeNull();
    expect(screen.queryByTestId('admin-nav-tag-item-break-glass')).toBeNull();
    await userEvent.click(view('people_projects'));
    expect(await screen.findByTestId('admin-nav-tag-item-access')).toHaveTextContent('Read only');
  }, testTimeout(30_000));

  it('tags no page for a person who can change them', async () => {
    await mount('/users');
    expect(screen.queryByTestId('admin-nav-tag-item-users')).toBeNull();
  }, testTimeout(30_000));

  it('shows the views as icons with names when the menu is collapsed', async () => {
    await mount('/users');
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    expect(within(screen.getByTestId('admin-nav')).queryByText('Models and spend')).toBeNull();
    expect(screen.getByRole('link', { name: /^Models and spend, \d+ pages?$/ })).toBe(view('models_spend'));
  }, testTimeout(30_000));
});

describe('a person with one view', () => {
  it('gets no switcher and no Home, and lands on the first page of the view', async () => {
    const security = JSON.parse(readFileSync(join(GOLDEN_DIR, 'security_auditor.golden.json'), 'utf8')) as ConsoleDocument;
    server.use(
      getGetAdminConsoleDocumentMockHandler({
        ...security,
        areas: security.areas.filter((area) => area.id === 'security'),
      }),
    );
    await mount('/');
    await vi.waitFor(() => expect(window.location.pathname).toBe('/admin/app/security/signals'));
    expect(screen.queryByTestId('admin-nav-views')).toBeNull();
    expect(screen.queryByTestId('admin-nav-item-home')).toBeNull();
  }, testTimeout(30_000));

  it('with Emergency access only, still has the menu footer with sign out and the way back', async () => {
    serve('emergency_access');
    window.history.replaceState(null, '', '/admin/app/');
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <RouterProvider router={createAdminRouter()} />
        </ThemeProvider>
      </QueryClientProvider>,
    );
    expect(await screen.findByTestId('admin-home')).toBeInTheDocument();
    expect(screen.getByTestId('admin-nav')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav-views')).toBeNull();
    expect(screen.queryByTestId('admin-nav-item-home')).toBeNull();
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    expect(await screen.findByTestId('admin-nav-back-to-app')).toBeInTheDocument();
    expect(screen.getByTestId('admin-nav-logout')).toBeInTheDocument();
  }, testTimeout(30_000));
});

describe('the pinned Open Kill switch link', () => {
  for (const role of ['super_admin', 'admin']) {
    it(`shows for ${role}, in every view, and only opens the page`, async () => {
      serve(role);
      await mount('/users');
      const link = screen.getByRole('link', { name: 'Open Kill switch' });
      expect(link).toHaveAttribute('href', '/admin/app/kill-switch');
      await userEvent.click(view('platform'));
      expect(screen.getByRole('link', { name: 'Open Kill switch' })).toBeInTheDocument();
      await userEvent.click(screen.getByTestId('admin-nav-open-kill-switch'));
      await vi.waitFor(() => expect(window.location.pathname).toBe('/admin/app/kill-switch'));
    }, testTimeout(30_000));
  }

  for (const role of ['llm_manager', 'project_administrator', 'security_auditor', 'emergency_access']) {
    it(`does not show for ${role}`, async () => {
      serve(role);
      await mount('/');
      expect(screen.queryByTestId('admin-nav-open-kill-switch')).toBeNull();
    }, testTimeout(30_000));
  }

  it('shows for a person who can only read Kill switch, as a way to the page', async () => {
    const document = JSON.parse(
      readFileSync(join(GOLDEN_DIR, 'admin.golden.json'), 'utf8').replace(
        /("id": "kill-switch",\s*"label_key": "[^"]*",\s*"level": )"write"/g,
        '$1"read"',
      ),
    ) as ConsoleDocument;
    server.use(getGetAdminConsoleDocumentMockHandler(document));
    await mount('/users');
    expect(screen.getByTestId('admin-nav-open-kill-switch')).toHaveAttribute('href', '/admin/app/kill-switch');
  }, testTimeout(30_000));

  it('is a red icon with a tooltip name and an accessible name when the menu is collapsed', async () => {
    await mount('/users');
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    const link = screen.getByTestId('admin-nav-open-kill-switch');
    expect(link).toHaveAccessibleName('Open Kill switch');
    expect(within(link).queryByText('Open Kill switch')).toBeNull();
    expect(screen.getByTestId('admin-nav-scroll')).not.toContainElement(link);
  }, testTimeout(30_000));
});
