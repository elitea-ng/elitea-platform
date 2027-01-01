/**
 * The admin command palette (issue 4202), mounted in the admin layout over the
 * server's golden capability documents.
 *
 * What these pin: the chord opens it from anywhere and stops the browser's own
 * Ctrl+K; a persona is offered only what its document opens and its lists are
 * never asked for (the network mock counts every request); a setting is found
 * by its field label; an entity group waits for the debounce, stops at five
 * rows and links to its page with the query; and the recent list is per user.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { AdminConsoleDocument } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { installWebStorageShim } from '../../test/webstorage';
import { AdminLayout } from './AdminLayout';
import { consoleGolden } from './__tests__/consoleActions';
import { guid } from '@/test/guid';

installWebStorageShim();

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

/** The routes the tests navigate to: each is a placeholder that names where it is. */
const PLACEHOLDER_PATHS = [
  '/',
  '/audit',
  '/users',
  '/projects',
  '/access',
  '/configuration',
  '/agent-policies',
  '/models/pricing',
  '/toolkits',
  '/security/access-history',
  '/security/signals',
  '/security/break-glass',
];

let requests: string[] = [];

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  requests = [];
  window.admin_ui_config = { user_id: '00000007-0000-4000-8001-000000000000' };
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
  delete window.admin_ui_config;
});

/** The super_admin document cut to `areas`. */
function personaOf(areas: readonly string[]): AdminConsoleDocument {
  const full = consoleGolden('super_admin');
  return { ...full, areas: full.areas.filter((area) => areas.includes(area.id)) };
}

function count(pattern: string): void {
  server.use(
    http.get(pattern, ({ request }) => {
      requests.push(new URL(request.url).pathname + new URL(request.url).search);
      return HttpResponse.json({ rows: [], total: 0, counts: { platform: 0, system: 0, team: 0, personal: 0 }, items: [], types: [], sections: [] });
    }),
  );
}

/** Every list the palette may ask, recorded; a persona that must not reach one is asserted against it. */
function countLists(): void {
  for (const pattern of [
    '*/console/auth_users/console',
    '*/console/projects/console',
    '*/console/gateway/models',
    '*/console/plugin_config_schemas/console',
    '*/console/toolkit_types/console',
    '*/console/access/role-definitions',
    '*/console/access/tokens',
  ]) {
    count(pattern);
  }
}

interface Mounted {
  readonly router: { readonly state: { readonly location: { readonly pathname: string; readonly hash: string; readonly search: unknown } } };
}

async function mountAdmin(document: AdminConsoleDocument, path = '/audit'): Promise<Mounted> {
  server.use(http.get('*/console/capabilities', () => HttpResponse.json(document)));
  const rootRoute = createRootRoute({ component: () => <AdminLayout /> });
  const routes = PLACEHOLDER_PATHS.map((placeholder) =>
    createRoute({
      getParentRoute: () => rootRoute,
      path: placeholder,
      component: () => (
        <div data-testid="page">
          <label>
            note
            <input data-testid="page-field" />
          </label>
          {placeholder}
        </div>
      ),
    }),
  );
  const router = createRouter({
    routeTree: rootRoute.addChildren(routes),
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  await screen.findByTestId('admin-nav');
  return { router };
}

async function openPalette(): Promise<HTMLInputElement> {
  fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
  await screen.findByTestId('admin-palette');
  return screen.getByTestId<HTMLInputElement>('admin-palette-input');
}

function optionNames(): string[] {
  const results = screen.queryByTestId('admin-palette-results');
  return results === null ? [] : within(results).queryAllByRole('option').map((option) => option.textContent ?? '');
}

describe('opening the palette', () => {
  it('opens on Mod+K from the page body and from a text field, and stops the browser taking the chord', async () => {
    await mountAdmin(consoleGolden('super_admin'));

    // `fireEvent` returns false when a handler called preventDefault.
    expect(fireEvent.keyDown(document.body, { key: 'k', ctrlKey: true })).toBe(false);
    expect(await screen.findByRole('dialog', { name: 'Search the console' })).toBeInTheDocument();
    fireEvent.keyDown(screen.getByTestId('admin-palette-input'), { key: 'Escape' });
    await waitFor(() => expect(screen.queryByTestId('admin-palette')).not.toBeInTheDocument());

    const field = screen.getByTestId('page-field');
    field.focus();
    expect(fireEvent.keyDown(field, { key: 'k', metaKey: true })).toBe(false);
    expect(await screen.findByTestId('admin-palette')).toBeInTheDocument();
  });

  it('closes on Escape and returns focus to where it came from', async () => {
    await mountAdmin(consoleGolden('super_admin'));
    const field = screen.getByTestId('page-field');
    field.focus();
    await openPalette();
    await waitFor(() => expect(screen.getByTestId('admin-palette-input')).toHaveFocus());

    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByTestId('admin-palette')).not.toBeInTheDocument());
    await waitFor(() => expect(field).toHaveFocus());
  });

  it('opens from the nav button, and on a slash only outside a field', async () => {
    await mountAdmin(consoleGolden('super_admin'));
    await userEvent.click(screen.getByTestId('admin-nav-search'));
    expect(await screen.findByTestId('admin-palette')).toBeInTheDocument();
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByTestId('admin-palette')).not.toBeInTheDocument());

    screen.getByTestId('page-field').focus();
    await userEvent.keyboard('/');
    expect(screen.queryByTestId('admin-palette')).not.toBeInTheDocument();

    (document.activeElement as HTMLElement).blur();
    await userEvent.keyboard('/');
    expect(await screen.findByTestId('admin-palette')).toBeInTheDocument();
  });

  it('is a combobox over a listbox: it names the highlighted option, moves with the arrows and announces the count', async () => {
    // Every list answers empty: a late answer would add rows under the arrows.
    countLists();
    await mountAdmin(consoleGolden('super_admin'));
    const input = await openPalette();
    expect(input).toHaveAttribute('role', 'combobox');
    await userEvent.type(input, 'audit');

    const results = await screen.findByRole('listbox', { name: 'Results' });
    expect(input).toHaveAttribute('aria-expanded', 'true');
    expect(input).toHaveAttribute('aria-controls', results.id);
    expect(input).toHaveAttribute('aria-autocomplete', 'list');
    const rows = within(results).getAllByRole('option');
    expect(input).toHaveAttribute('aria-activedescendant', rows[0]!.id);
    expect(rows[0]).toHaveClass('Mui-focused');
    await userEvent.keyboard('{ArrowDown}');
    expect(input).toHaveAttribute('aria-activedescendant', rows[1]!.id);
    expect(rows[1]).toHaveClass('Mui-focused');
    expect(rows[0]).not.toHaveClass('Mui-focused');
    // The highlight wraps and the field keeps the focus throughout.
    await userEvent.keyboard('{ArrowUp}{ArrowUp}');
    expect(input).toHaveAttribute('aria-activedescendant', rows[rows.length - 1]!.id);
    expect(input).toHaveFocus();
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent(/^\d+ results?$/));
  });

  it('opens the highlighted option on Enter and closes on Escape from the field', async () => {
    const { router } = await mountAdmin(consoleGolden('super_admin'), '/users');
    const input = await openPalette();
    await userEvent.type(input, 'audit');
    await screen.findByRole('listbox', { name: 'Results' });
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByTestId('admin-palette')).not.toBeInTheDocument());
    expect(router.state.location.pathname).toBe('/users');

    const again = await openPalette();
    await userEvent.type(again, 'audit');
    await screen.findByRole('listbox', { name: 'Results' });
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(router.state.location.pathname).toBe('/audit'));
  });

  it('opens a clicked option in a new tab with Cmd, and in the same tab with a plain click', async () => {
    const opened: string[] = [];
    const open = vi.spyOn(window, 'open').mockImplementation((url?: string | URL) => {
      opened.push(String(url));
      return null;
    });
    try {
      const { router } = await mountAdmin(consoleGolden('super_admin'), '/users');
      const input = await openPalette();
      await userEvent.type(input, 'audit');
      const option = (await screen.findAllByRole('option'))[0]!;
      fireEvent.click(option, { metaKey: true });
      expect(opened).toHaveLength(1);
      expect(opened[0]).toMatch(/\/audit$/);
      expect(router.state.location.pathname).toBe('/users');

      const again = await openPalette();
      await userEvent.type(again, 'audit');
      await userEvent.click((await screen.findAllByRole('option'))[0]!);
      await waitFor(() => expect(router.state.location.pathname).toBe('/audit'));
      expect(opened).toHaveLength(1);
    } finally {
      open.mockRestore();
    }
  });

  it('returns the focus to the button that opened it', async () => {
    await mountAdmin(consoleGolden('super_admin'));
    const button = screen.getByTestId('admin-nav-search');
    await userEvent.click(button);
    await screen.findByTestId('admin-palette');
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByTestId('admin-palette')).not.toBeInTheDocument());
    expect(button).toHaveFocus();
  });
});

describe('what a persona is offered', () => {
  it('lists no Users, Models or Configuration entry and asks none of their lists for a persona with only Security items', async () => {
    countLists();
    await mountAdmin(personaOf(['security']));
    const input = await openPalette();

    await userEvent.type(input, 'users');
    expect(await screen.findByText('No results for “users”.')).toBeInTheDocument();
    await userEvent.clear(input);
    await userEvent.type(input, 'configuration');
    expect(await screen.findByText('No results for “configuration”.')).toBeInTheDocument();
    await userEvent.clear(input);
    await userEvent.type(input, 'pricing');
    expect(await screen.findByText('No results for “pricing”.')).toBeInTheDocument();

    // Past the debounce, with two characters typed: nothing asked.
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(requests).toEqual([]);

    await userEvent.clear(input);
    await userEvent.type(input, 'audit');
    expect(optionNames().some((name) => name.startsWith('Audit'))).toBe(true);
    expect(optionNames().some((name) => name.startsWith('Users'))).toBe(false);
  });

  it('finds a page by its name together with its tabs', async () => {
    await mountAdmin(consoleGolden('super_admin'));
    const input = await openPalette();
    await userEvent.type(input, 'audit');

    const group = (id: string) => within(screen.getByTestId(`admin-palette-group-${id}`));
    expect(group('pages').getByRole('option', { name: /^Audit/ })).toBeInTheDocument();
    expect(group('tabs').getByRole('option', { name: /Access history/ })).toBeInTheDocument();
    // A listbox holds options and groups only: a list item in it is not announced as an option.
    const list = screen.getByRole('listbox');
    expect(within(list).getByRole('group', { name: 'Tabs' })).toBe(screen.getByTestId('admin-palette-group-tabs'));
    expect(list.querySelector('ul, li:not([role="option"])')).toBeNull();
  });

  it('finds a setting by its field label and opens its section', async () => {
    server.use(
      http.get('*/console/plugin_config_schemas/console', ({ request }) => {
        requests.push(new URL(request.url).pathname);
        return HttpResponse.json({
          sections: [
            {
              id: 'chat_limits',
              title: 'Chat limits',
              fields: [{ key: 'chat_max_upload_count', type: 'integer', title: 'Maximum uploads per message' }],
            },
          ],
        });
      }),
    );
    const { router } = await mountAdmin(consoleGolden('super_admin'));
    const input = await openPalette();
    await userEvent.type(input, 'uploads per');

    const option = await screen.findByRole('option', { name: /Maximum uploads per message/ });
    expect(option).toHaveTextContent('Configuration › Chat limits');
    await userEvent.click(option);

    await waitFor(() => expect(router.state.location.pathname).toBe('/configuration'));
    expect(router.state.location.hash).toBe('chat_limits');
  });

  it('finds a setting by its key, ignoring case and diacritics', async () => {
    server.use(
      http.get('*/console/plugin_config_schemas/console', () =>
        HttpResponse.json({ sections: [{ id: 'resources', title: 'Centre d’aide', fields: [{ key: 'help_links', type: 'array', title: 'Liens' }] }] }),
      ),
    );
    await mountAdmin(consoleGolden('super_admin'));
    const input = await openPalette();
    await userEvent.type(input, 'CENTRE D’AIDE');
    expect(await screen.findByRole('option', { name: /^Centre d’aide/ })).toBeInTheDocument();
    await userEvent.clear(input);
    await userEvent.type(input, 'help_LINKS');
    expect(await screen.findByRole('option', { name: /Liens/ })).toBeInTheDocument();
  });
});

describe('finding a page by plain words', () => {
  const found = async (query: string): Promise<string[]> => {
    const input = await openPalette();
    await userEvent.type(input, query);
    await screen.findByTestId('admin-palette-results');
    return optionNames();
  };

  it.each([
    ['invite', 'Users'],
    ['sso', 'Identity providers'],
    ['login', 'Identity providers'],
    ['price', 'Models and pricing'],
    ['stop', 'Kill switch'],
  ])('finds %s by a plain word', async (query, page) => {
    await mountAdmin(consoleGolden('super_admin'));
    const names = await found(query);
    expect(names.some((name) => name.startsWith(page))).toBe(true);
  });

  it('needs every word, in any order', async () => {
    await mountAdmin(consoleGolden('super_admin'));
    const names = await found('agents stop');
    expect(names.some((name) => name.startsWith('Kill switch'))).toBe(true);
    await userEvent.type(screen.getByTestId('admin-palette-input'), ' zzzz');
    await waitFor(() => expect(optionNames()).toEqual([]));
  });

  it('lists every page the roles open when nothing is typed, and names no page twice', async () => {
    const document = consoleGolden('super_admin');
    await mountAdmin(document);
    await openPalette();
    const open = document.areas.flatMap((area) => area.items);
    await screen.findByTestId('admin-palette-group-view-security');
    const names = optionNames();
    expect(names.length).toBe(new Set(names).size);
    expect(names.length).toBeGreaterThanOrEqual(open.length - 5);
    expect(names.length).toBeGreaterThan(12);
  });

  it('groups an empty search by work view and names the view in each typed result', async () => {
    await mountAdmin(consoleGolden('security_auditor'));
    await openPalette();
    // The auditor opens pages in two views and no others.
    await screen.findByTestId('admin-palette-group-view-security');
    expect(screen.getByTestId('admin-palette-group-view-people_projects')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-palette-group-view-platform')).not.toBeInTheDocument();
    expect(screen.queryByTestId('admin-palette-group-pages')).not.toBeInTheDocument();
    expect(within(screen.getByTestId('admin-palette-group-view-security')).getAllByRole('option')[0]).toHaveTextContent('Security');

    await userEvent.type(screen.getByTestId('admin-palette-input'), 'audit');
    const option = await screen.findByTestId('admin-palette-option-page:audit-trail');
    expect(option).toHaveTextContent('Security');
  });

  it('lists the pages of an LLM manager in two views, and finds a page by the name of its view', async () => {
    await mountAdmin(consoleGolden('llm_manager'));
    const input = await openPalette();
    await screen.findByTestId('admin-palette-group-view-models_spend');
    expect(screen.getByTestId('admin-palette-group-view-people_projects')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-palette-group-view-security')).not.toBeInTheDocument();

    await userEvent.type(input, 'models and spend');
    expect(await screen.findByTestId('admin-palette-option-page:providers-models')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-palette-option-page:projects')).not.toBeInTheDocument();
  });

  it('ends the list with the number of matching pages that need another role', async () => {
    await mountAdmin(personaOf(['security']));
    const input = await openPalette();
    await userEvent.type(input, 'invite');
    const note = await screen.findByTestId('admin-palette-closed');
    expect(note).toHaveTextContent(/more page(s)? need(s)? another role/);
    expect(optionNames().some((name) => name.startsWith('Users'))).toBe(false);
  });
});

describe('the entity groups', () => {
  const USERS = Array.from({ length: 6 }, (_, index) => ({
    id: guid(100 + index),
    name: `Ada ${String(index)}`,
    email: `ada${String(index)}@example.test`,
    last_login: null,
    suspended: false,
    is_admin: false,
    admin_roles: [],
  }));

  function serveUsers(): void {
    server.use(
      http.get('*/console/auth_users/console', ({ request }) => {
        requests.push(new URL(request.url).search);
        return HttpResponse.json({ rows: USERS, total: 6, counts: { platform: 6, system: 0 } });
      }),
    );
  }

  it('waits for two characters and the debounce, asks once, and shows five rows and an all-results row', async () => {
    serveUsers();
    const { router } = await mountAdmin(consoleGolden('super_admin'));
    const input = await openPalette();

    await userEvent.type(input, 'a');
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(requests).toEqual([]);

    await userEvent.type(input, 'da');
    // Still inside the 250 ms debounce: no request yet.
    expect(requests).toEqual([]);
    const users = await screen.findByTestId('admin-palette-group-users');
    expect(requests).toHaveLength(1);
    expect(requests[0]).toContain('search=ada');
    const rows = within(users).getAllByRole('option');
    expect(rows).toHaveLength(6);
    expect(rows[0]).toHaveTextContent('Ada 0');
    expect(rows[4]).toHaveTextContent('Ada 4');
    expect(rows[5]).toHaveTextContent('All users results for “ada”');

    await userEvent.click(rows[5]!);
    await waitFor(() => expect(router.state.location.pathname).toBe('/users'));
    expect(router.state.location.search).toEqual({ q: 'ada' });
  });

  it('opens an entity in the owning page prefilled with its name, and in a new tab with Ctrl+Enter', async () => {
    serveUsers();
    const opened: string[] = [];
    const open = vi.spyOn(window, 'open').mockImplementation((url?: string | URL) => {
      opened.push(String(url));
      return null;
    });
    try {
      const { router } = await mountAdmin(consoleGolden('super_admin'));
      const input = await openPalette();
      await userEvent.type(input, 'ada');
      await screen.findByTestId('admin-palette-group-users');
      await userEvent.keyboard('{Control>}{Enter}{/Control}');
      expect(opened).toHaveLength(1);
      expect(opened[0]).toMatch(/^\/?.*\/users\?q=Ada\+0$/);

      await openPalette();
      await userEvent.type(screen.getByTestId('admin-palette-input'), 'ada');
      await screen.findByTestId('admin-palette-group-users');
      await userEvent.keyboard('{Enter}');
      await waitFor(() => expect(router.state.location.pathname).toBe('/users'));
      expect(router.state.location.search).toEqual({ q: 'Ada 0' });
    } finally {
      open.mockRestore();
    }
  });
});

describe('the recent list', () => {
  it('shows the rows last chosen when nothing is typed, per user id', async () => {
    await mountAdmin(consoleGolden('super_admin'));
    let input = await openPalette();
    // Nothing typed lists every page the document opens, uncapped.
    expect(await screen.findByTestId('admin-palette-group-view-security')).toBeInTheDocument();

    await userEvent.type(input, 'audit');
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(screen.queryByTestId('admin-palette')).not.toBeInTheDocument());

    input = await openPalette();
    const recent = await screen.findByTestId('admin-palette-group-recent');
    expect(within(recent).getByRole('option', { name: /^Audit/ })).toBeInTheDocument();
    expect(window.localStorage.getItem('el.admin.palette.recent.00000007-0000-4000-8001-000000000000')).toContain('page:audit-trail');
    expect(window.localStorage.getItem('el.admin.palette.recent.00000008-0000-4000-8001-000000000000')).toBeNull();
    expect(input).toHaveValue('');
  });

  it('leaves out a recent row the document no longer opens', async () => {
    window.localStorage.setItem(
      'el.admin.palette.recent.00000007-0000-4000-8001-000000000000',
      JSON.stringify([{ key: 'page:users', group: 'pages', label: 'Users', gate: 'users', target: { to: '/users' } }]),
    );
    await mountAdmin(personaOf(['security']));
    await openPalette();
    expect(screen.queryByTestId('admin-palette-group-recent')).not.toBeInTheDocument();
  });
});
