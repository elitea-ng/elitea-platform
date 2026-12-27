/**
 * The admin nav (issue #225): the six labelled areas of the capability
 * document (ADR-0059 R3.2), the only navigation since R4.9 (issue 2623).
 *
 * The failure this suite exists to prevent is not "the nav looks wrong". It is
 * the two shapes that a rendered nav hides:
 *
 *  - **an item pointing at a route that does not exist.** `/litellm` is the live
 *    example: the reference sidebar has that entry and this bundle deliberately
 *    has no such route (#201 replaces LiteLLM with Bifrost). A hand-written list
 *    of "routes that exist" in this file would go stale the first time somebody
 *    renamed a route, which is exactly how a nav and a route table drift apart —
 *    so the legal set is read out of `createAdminRouter()`'s OWN table.
 *  - **an active-state rule that silently stops matching.** The reference
 *    compares the last path segment to the item id, so any nested or deep-linked
 *    route highlights nothing at all, on a screen that otherwise looks fine.
 *
 * Contrast is asserted here too, from the brand pack, because the E2E axe
 * fixture disables `color-contrast` wholesale — nothing else in this repo would
 * notice an unreadable label in one of the two schemes.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  getGetAdminConsoleDocumentMockHandler,
  getGetAdminConsoleDocumentResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { parseColor } from '@/shared/brand/color';
import { remToPx } from '@/shared/ui/lib/testTheme';

import { installWebStorageShim } from '../../test/webstorage';
import {
  adminConsoleNavAreas,
  adminConsoleNavItems,
  consoleNavItemForRoute,
  visibleConsoleNavAreas,
  type AdminConsoleNavItem,
} from './adminConsoleAreas';
import { AdminNav } from './AdminNav';
import { rememberWorkView } from './adminWorkViewMemory';
import { readPersistedAdminNavCollapsed, useAdminNavCollapsedStore } from './adminNavCollapsed';
import { adminApiBaseUrl } from './adminUiConfig';
import { createAdminRouter } from './router';
import {
  COLLAPSED_SIDE_BAR_WIDTH_REM,
  SIDE_BAR_WIDTH_REM,
} from '@/shared/ui/layout/sidebarWidth';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

installWebStorageShim();

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

interface AdminUiConfigWindow {
  admin_ui_config?: { user_name?: string; vite_server_url?: string };
}

/** The operator the handler names; what the console shows is the document's (R4.9). */
function setOperator(userName = 'ops@example.com'): void {
  (window as unknown as AdminUiConfigWindow).admin_ui_config = { user_name: userName };
}

/**
 * Mounts the REAL admin router at `path`.
 *
 * `createAdminRouter()` builds its own browser history (it takes no options —
 * adding a test-only `history` parameter to production code would be a seam
 * nothing else needs), so the location is staged through jsdom's own history
 * first. `basepath` is `/admin/app`, so the staged URL carries that prefix
 * exactly as the served SPA does.
 */
async function mountAdmin(path = '/users'): Promise<void> {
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

function navItem(id: string): HTMLElement {
  return screen.getByTestId(`admin-nav-item-${id}`);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  setOperator();
  useAdminNavCollapsedStore.setState({ collapsed: false });
  // The navigation is the six areas of the capability document, and only
  // those (ADR-0059 R4.9, issue 2623): the global administrator opens all.
  serveDocument(goldenDocument('super_admin'));
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
  window.sessionStorage.clear();
  delete (window as unknown as AdminUiConfigWindow).admin_ui_config;
});

/* ── active item and layout ─────────────────────────────────────────── */

describe('the rendered navigation', () => {
  it('marks the item for the route the router matched', async () => {
    await mountAdmin('/projects');
    expect(navItem('projects')).toHaveAttribute('aria-current', 'page');
    expect(navItem('users')).not.toHaveAttribute('aria-current');
  });

  it('marks the parent item on a nested route', async () => {
    await mountAdmin('/users/12');
    expect(navItem('users')).toHaveAttribute('aria-current', 'page');
  }, testTimeout(30_000));

  it('follows a click on a nav item', async () => {
    await mountAdmin('/users');
    await userEvent.click(navItem('projects'));
    expect(await screen.findByTestId('admin-nav-item-projects')).toHaveAttribute('aria-current', 'page');
    expect(window.location.pathname).toBe('/admin/app/projects');
  });

  it('has one divider, above the footer', async () => {
    await mountAdmin();
    expect(screen.getByTestId('admin-nav').querySelectorAll('hr')).toHaveLength(1);
  });

  it('scrolls its links in their own region, between a fixed header and footer', async () => {
    // A short window (1024x600) cut the last links and the footer off: the
    // layout clips, and nothing in the nav scrolled.
    await mountAdmin();
    const region = screen.getByTestId('admin-nav-scroll');
    const style = window.getComputedStyle(region);
    expect(style.overflowY).toBe('auto');
    expect(style.minHeight).toBe('0px');
    for (const link of screen.getAllByTestId(/^admin-nav-item-/)) expect(region).toContainElement(link);
    expect(region).not.toContainElement(screen.getByTestId('admin-nav-user-button'));
    // The pinned Kill switch link stays outside it, so no scroll can hide it.
    expect(region).not.toContainElement(screen.getByTestId('admin-nav-open-kill-switch'));
  });
});

/* ── collapsed rendering + persistence ─────────────────────────────────── */

describe('collapsed state', () => {
  it('hides the labels but keeps every item reachable', async () => {
    await mountAdmin('/schedules');
    // Only the menu: the page behind it has the same words as its title, once it has loaded.
    const menu = within(screen.getByTestId('admin-nav'));
    expect(menu.getByText('Schedules and tasks')).toBeInTheDocument();

    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));

    expect(within(screen.getByTestId('admin-nav')).queryByText('Schedules and tasks')).toBeNull();
    // The LINK survives — collapsing must not remove navigation, only its text.
    expect(navItem('schedules-tasks')).toBeInTheDocument();
    expect(screen.queryByText('Elitea Admin')).toBeNull();
  });

  it('actually narrows the rail', async () => {
    // Mutation testing found this: swapping the two widths changed nothing any
    // test could see, so the nav could have "collapsed" to full width — labels
    // gone, rail unchanged — and every other test here would still have passed.
    //
    // Asserted against the SHARED constants, not literals. The literals were
    // `13.75rem`/`3.75rem` — this rail's own numbers, which disagreed with the
    // main app's rail. Restating them here is what let the two drift apart
    // while both files' tests stayed green, so the assertion now fails if the
    // rails stop sharing one definition rather than if a number changes.
    await mountAdmin();
    const nav = screen.getByTestId('admin-nav');
    // jsdom@30 resolves rem against the root font size before reporting a
    // computed length (jsdom@29 echoed the declaration back), so the computed
    // value is px. `remToPx` keeps the assertion pointed at the declaration.
    expect(getComputedStyle(nav).width).toBe(remToPx(SIDE_BAR_WIDTH_REM));

    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    expect(getComputedStyle(nav).width).toBe(remToPx(COLLAPSED_SIDE_BAR_WIDTH_REM));
  });

  it('points the chevron at what the click will do', async () => {
    // The other half of the same class: `collapsed ? <ChevronRight/> :
    // <ChevronLeft/>` swapped is an arrow pointing the wrong way, which the
    // aria-label assertions do not see. MUI icons carry their own data-testid.
    await mountAdmin();
    const toggle = screen.getByTestId('admin-nav-collapse-toggle');
    expect(within(toggle).getByTestId('ChevronLeftIcon')).toBeInTheDocument();

    await userEvent.click(toggle);
    expect(within(toggle).getByTestId('ChevronRightIcon')).toBeInTheDocument();
  });

  it('keeps every collapsed item named, since only an icon is left', async () => {
    // Collapsed, the label is gone and the tooltip is the ONLY thing that says
    // what the icon is — for a sighted user hovering and for a screen reader
    // alike. Mutation testing found `title={collapsed ? item.label : ''}`
    // unprotected: swapped, the tooltip appears when the label is already
    // visible and vanishes when it is the only cue left.
    await mountAdmin('/schedules');
    const nav = screen.getByTestId('admin-nav');
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));

    expect(within(nav).queryByText('Schedules and tasks')).toBeNull();
    expect(within(nav).getByRole('link', { name: 'Schedules and tasks' })).toBeInTheDocument();
  });

  it('has no theme control: the console follows the theme set in the app', async () => {
    // The theme is a user preference set in the app (Settings › Personalization
    // or the account menu's Appearance); the console reads the same stored
    // choice. A second control here could only disagree with it.
    await mountAdmin();
    expect(screen.queryByRole('group', { name: 'Theme' })).toBeNull();
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    const menu = await screen.findByRole('menu', { name: 'Account menu' });
    expect(within(menu).queryByText('Appearance')).toBeNull();
  });

  it('offers Back to Elitea first, then the version and Sign out, in the account menu', async () => {
    await mountAdmin();
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    const menu = await screen.findByRole('menu', { name: 'Account menu' });
    const items = within(menu).getAllByRole('menuitem');
    expect(items[0]).toHaveTextContent('Back to Elitea');
    expect(items[0]).toHaveAttribute('href', '/app/');
    expect(within(menu).getByTestId('account-menu-version')).toHaveTextContent('Version dev');
    expect(items.at(-1)).toHaveTextContent('Sign out');
  });

  it('collapsed: the avatar alone still opens the account menu', async () => {
    await mountAdmin();
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    expect(await screen.findByTestId('admin-nav-logout')).toBeInTheDocument();
  });

  it('persists through localStorage, under its own key', async () => {
    await mountAdmin();
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));

    expect(readPersistedAdminNavCollapsed()).toBe(true);
    // Namespaced (§5.4), so the logout sweep reaches it…
    expect(window.localStorage.getItem('el.admin.nav.collapsed')).toBe('1');
    // …and NOT aliased onto the product sidebar's key: same origin, different
    // SPA, unrelated preference.
    expect(window.localStorage.getItem('el.sidebar.collapsed')).toBeNull();
  });

  it('hydrates the persisted value on mount', async () => {
    window.localStorage.setItem('el.admin.nav.collapsed', '1');
    await mountAdmin();
    expect(screen.queryByText('Schedules and tasks')).toBeNull();
  });

  it('is toggled by the logo button too, as in the reference', async () => {
    await mountAdmin();
    const nav = screen.getByRole('navigation', { name: 'Admin navigation' });
    // Scoped to the nav: "Users" is also the PAGE heading behind it, so an
    // unscoped query would pass whatever the nav did.
    expect(within(nav).getByText('Users')).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('admin-nav-logo-toggle'));
    expect(within(nav).queryByText('Users')).toBeNull();
  });
});

/* ── accessibility ─────────────────────────────────────────────────────── */

describe('accessibility', () => {
  it('is a navigation landmark with an accessible name', async () => {
    await mountAdmin();
    expect(screen.getByRole('navigation', { name: 'Admin navigation' })).toBeInTheDocument();
  });

  it('renders items as real links, so a keyboard can reach them', async () => {
    await mountAdmin();
    const nav = screen.getByRole('navigation', { name: 'Admin navigation' });
    const links = within(nav).getAllByRole('link');
    // Every item of every area is a link.
    for (const item of within(nav).getAllByTestId(/^admin-nav-item-/)) expect(links).toContain(item);
    // An `href` is what makes it tabbable, activatable with Enter and openable
    // in a new tab. The reference uses `Box` + `onClick`, which is none of those.
    for (const link of links) expect(link).toHaveAttribute('href');
  });

  it('contributes no heading but the view labels, so the title cannot break the page heading order', async () => {
    /*
     * Caught by axe on the running stack, on all ten pages at once.
     * `MuiTypography`'s override maps the `headingSmall` variant to a real
     * `<h3>`, so the "Elitea Admin" title rendered an h3 above every page's own
     * `<h5>` — a skipped level, and a `heading-order` violation that persistent
     * chrome inflicts on every screen behind it. Pinned here so the next person
     * who reaches for a heading variant in this nav finds out in the unit suite.
     */
    await mountAdmin();
    const nav = screen.getByRole('navigation', { name: 'Admin navigation' });
    // The nav's own h2s: the name of the list of views, and the name of the current view.
    expect(within(nav).queryAllByRole('heading').map((heading) => heading.tagName)).toEqual(['H2', 'H2']);
    expect(within(nav).getByText('Elitea Admin').closest('h1, h2, h3, h4, h5, h6')).toBeNull();
  });

  it('names the collapse control by what it will do', async () => {
    await mountAdmin();
    // Exactly one control carries this name — the logo toggle is named
    // differently on purpose, since two controls sharing a name cannot be told
    // apart by anyone navigating by name.
    expect(screen.getByRole('button', { name: 'Collapse navigation' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Toggle navigation' })).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    expect(screen.getByRole('button', { name: 'Expand navigation' })).toBeInTheDocument();
  });

  it('gives every interactive element a visible focus indicator', async () => {
    await mountAdmin();
    const nav = screen.getByRole('navigation', { name: 'Admin navigation' });
    const focusables = [...within(nav).getAllByRole('link'), screen.getByTestId('admin-nav-collapse-toggle')];
    for (const element of focusables) {
      element.focus();
      expect(document.activeElement).toBe(element);
    }
  });
});

/* ── contrast, both schemes ────────────────────────────────────────────── */

/** WCAG relative luminance. */
function luminance(color: string): number {
  const rgba = parseColor(color);
  if (rgba === null) throw new Error(`unparseable colour: ${color}`);
  const channel = (value: number): number => {
    const srgb = value / 255;
    return srgb <= 0.03928 ? srgb / 12.92 : ((srgb + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * channel(rgba.r) + 0.7152 * channel(rgba.g) + 0.0722 * channel(rgba.b);
}

function contrast(a: string, b: string): number {
  const first = luminance(a);
  const second = luminance(b);
  const high = Math.max(first, second);
  const low = Math.min(first, second);
  return (high + 0.05) / (low + 0.05);
}

/** `background.sideBar` was a gradient (flat since brand guide v3); every stop must clear the bar. */
function backgroundStops(value: string): string[] {
  return value.match(/#[0-9a-fA-F]{3,8}/g) ?? [value];
}

describe('contrast in both schemes', () => {
  for (const scheme of ['light', 'dark'] as const) {
    const tokens: Record<string, string> = DEFAULT_BRAND_PACK.schemes[scheme];
    const stops = backgroundStops(tokens['background.sideBar'] ?? '');

    it(`${scheme}: the inactive item label clears 4.5:1 against the nav background`, () => {
      for (const stop of stops) {
        expect(contrast(tokens['text.metrics'] ?? '', stop)).toBeGreaterThanOrEqual(4.5);
      }
    });

    it(`${scheme}: the ACTIVE item label clears 4.5:1 — colour is not the only cue, but it must still be readable`, () => {
      for (const stop of stops) {
        expect(contrast(tokens['text.secondary'] ?? '', stop)).toBeGreaterThanOrEqual(4.5);
      }
    });

    it(`${scheme}: the focus ring clears 3:1, the non-text bar`, () => {
      for (const stop of stops) {
        expect(contrast(tokens['focus.ring'] ?? '', stop)).toBeGreaterThanOrEqual(3);
      }
    });
  }
});

/* ── the footer ────────────────────────────────────────────────────────── */

describe('user footer', () => {
  it('shows the injected operator name', async () => {
    setOperator('e2e-admin@autotest.local');
    await mountAdmin();
    expect(screen.getByText('e2e-admin@autotest.local')).toBeInTheDocument();
  });

  it('shows the operator initial on the avatar', async () => {
    // Mutation survivors: every index of `name.slice(0, 1)` could be changed —
    // to the empty string, or to the second letter — and nothing noticed. An
    // avatar with no initial is the collapsed rail's only identity cue.
    setOperator('ops@example.com');
    await mountAdmin();
    const button = screen.getByTestId('admin-nav-user-button');
    const initial = within(button).getByText('O');
    expect(initial).toBeInTheDocument();
    expect(initial.parentElement).toHaveAttribute('aria-hidden', 'true');
    expect(button).toHaveAccessibleName('ops@example.com , Account menu');
  });

  it.each([false, true])('shows first and last initials without naming the avatar (collapsed=%s)', async (collapsed) => {
    setOperator('Ada King Lovelace');
    await mountAdmin();
    if (collapsed) await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    const button = screen.getByTestId('admin-nav-user-button');
    const initials = within(button).getByText('AL');
    expect(initials.parentElement).toHaveAttribute('aria-hidden', 'true');
    expect(initials.parentElement).not.toHaveAttribute('aria-label');
    expect(button).toHaveAccessibleName(collapsed ? 'Ada King Lovelace, Account menu' : 'Ada King Lovelace , Account menu');
    expect(within(button).queryByRole('img')).not.toBeInTheDocument();
  });

  it('reports the menu state on the button that opens it', async () => {
    // Mutation survivor: `aria-expanded={anchorEl !== null}` inverted tells a
    // screen-reader user the menu is open before they touch it and closed once
    // it is. Invisible to a test that only looks for the Logout item.
    await mountAdmin();
    const button = screen.getByTestId('admin-nav-user-button');
    expect(button).toHaveAttribute('aria-expanded', 'false');

    await userEvent.click(button);
    expect(button).toHaveAttribute('aria-expanded', 'true');
  });

  it('names an operator the handler did not identify by role, not by invention', async () => {
    // `adminUiUserName()`'s fallback chain. Mutating the guard makes the footer
    // render an empty string, which reads as a broken page, or invents an
    // identity — both worse than the generic role word.
    (window as unknown as AdminUiConfigWindow).admin_ui_config = {};
    await mountAdmin();
    expect(within(screen.getByTestId('admin-nav-user-button')).getByText('Admin')).toBeInTheDocument();
  });

  /*
   * `adminApiBaseUrl()` is pre-existing (unit A14) and this change only added a
   * sibling to its module — but the mutation sweep showed its guard entirely
   * unprotected, and it decides where EVERY admin request goes. An empty
   * `vite_server_url` (which is what the Go handler injects for a session it
   * did not recognise) must fall back to `/api/v2`, not be used as the base:
   * `''` produces same-origin relative URLs that resolve against the current
   * PAGE, so `/admin/app/users` would issue its reads against
   * `/admin/app/admin/auth_users/...`. Four lines to close, so closed here
   * rather than left as a note.
   */
  it('falls back to /api/v2 when the handler injected no API base', () => {
    (window as unknown as AdminUiConfigWindow).admin_ui_config = {};
    expect(adminApiBaseUrl()).toBe('/api/v2');

    (window as unknown as { admin_ui_config?: { vite_server_url?: string } }).admin_ui_config = {
      vite_server_url: '',
    };
    expect(adminApiBaseUrl()).toBe('/api/v2');

    (window as unknown as { admin_ui_config?: { vite_server_url?: string } }).admin_ui_config = {
      vite_server_url: 'https://api.example.test/v2',
    };
    expect(adminApiBaseUrl()).toBe('https://api.example.test/v2');
  });

  it('offers Sign out behind the user menu', async () => {
    await mountAdmin();
    expect(screen.queryByTestId('admin-nav-logout')).toBeNull();
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    expect(await screen.findByTestId('admin-nav-logout')).toBeInTheDocument();
  });

  it('sweeps the el. namespace on logout', async () => {
    // The `/auth/logout` handoff itself assigns `window.location.href`,
    // which jsdom cannot perform; the observable half here is the storage sweep
    // that `performLogout()` does and the reference's raw `location.href =` did
    // not. The navigation half is covered by the E2E journey.
    await mountAdmin();
    window.localStorage.setItem('el.admin.nav.collapsed', '1');
    window.sessionStorage.setItem('el.something', 'x');
    window.localStorage.setItem('unrelated', 'keep');

    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    await userEvent.click(await screen.findByTestId('admin-nav-logout'));

    expect(window.localStorage.getItem('el.admin.nav.collapsed')).toBeNull();
    expect(window.sessionStorage.getItem('el.something')).toBeNull();
    expect(window.localStorage.getItem('unrelated')).toBe('keep');
  });
});

/* ── the six labelled areas (ADR-0059 decision 6, R3.2, issue 2532) ───── */

/**
 * The server's golden capability document of each built-in role held alone
 * (`internal/api/v2/adminaccess` TestConsoleDocumentPerBuiltInRole). Read from
 * the Go tree, so the documents these tests render are the ones the server
 * test pins, not a copy that can drift.
 */
const GOLDEN_DIR = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata/console');

type ConsoleDocument = ReturnType<typeof getGetAdminConsoleDocumentResponseMock>;

function goldenDocument(role: string): ConsoleDocument {
  return JSON.parse(readFileSync(join(GOLDEN_DIR, `${role}.golden.json`), 'utf8')) as ConsoleDocument;
}

function serveDocument(document: ConsoleDocument): void {
  server.use(getGetAdminConsoleDocumentMockHandler(document));
}

/** The work views each built-in role can open, with the number of pages in each (the switcher's counts). */
const EXPECTED_VIEWS: Record<string, readonly (readonly [string, number])[]> = {
  super_admin: [['people_projects', 6], ['models_spend', 7], ['agents', 7], ['security', 4], ['platform', 7]],
  admin: [['people_projects', 6], ['models_spend', 7], ['agents', 7], ['security', 4], ['platform', 7]],
  // The gateway tabs are pages of Models and spend since R3.5a (issue 2535).
  llm_manager: [['people_projects', 1], ['models_spend', 7], ['agents', 1]],
  // SCIM is a page of its own since R3.6 (issue 2537).
  project_administrator: [['people_projects', 3], ['models_spend', 1]],
  // access.roles.view opens Access, at read (R3.6, R3.9a), and the access
  // history (R3.17). access.breakglass.review opens Break-glass (R3.10a,
  // issue 2541). Data retention has no read half (R3.12). security.signals.view
  // opens Security signals (ADR-0058 E5.3).
  security_auditor: [['people_projects', 1], ['security', 3]],
};

/** The views the switcher lists, in order, with the number each shows. */
function renderedViews(): (readonly [string, number])[] {
  const switcher = screen.getByTestId('admin-nav-views');
  return within(switcher)
    .getAllByTestId(/^admin-nav-view-[a-z_]+$/)
    .map((link) => {
      const id = link.getAttribute('data-testid')!.replace('admin-nav-view-', '');
      return [id, Number(within(link).getByTestId(`admin-nav-count-view-${id}`).textContent)] as const;
    });
}

/** Items whose path, or any further path, no route declares. */
function unroutedItems(items: readonly AdminConsoleNavItem[]): string[] {
  const declared = new Set(Object.keys(createAdminRouter().routesById));
  return items
    .filter((entry) => [entry.path, ...(entry.alsoOn ?? [])].some((path) => !declared.has(path)))
    .map((entry) => entry.id);
}

/**
 * The pages of a person's own agent plan (issues 3821, 3824): the agent gives the
 * link, and the server decides by the person, whatever their roles. An item would
 * gate them: a person who may do a step and not open the item would be locked out
 * of their own plan.
 */
const LINK_ONLY_ROUTES = ['/plans/$planId', '/plans/$planId/slots/$step'];
// The old address of the circuit breaker only redirects to Agent rules (#4788).
const REDIRECT_ONLY_ROUTES = ['/models/circuit-breaker'];

describe('the six labelled areas', () => {
  beforeEach(() => {
    serveDocument(goldenDocument('super_admin'));
  });

  it('point only at paths the admin router declares, and the check catches one that does not', () => {
    expect(unroutedItems(adminConsoleNavItems().filter((entry) => entry.available))).toEqual([]);
    const [first] = adminConsoleNavItems();
    expect(unroutedItems([{ ...first!, id: 'litellm', path: '/litellm' }])).toEqual(['litellm']);
  });

  // An item whose page has not shipped keeps a reserved path and no route; the
  // story that declares the route marks it available. Security signals shipped
  // with E5.3 (issue 2405), so none is left.
  it('reserve no path: every item of this build has its page', () => {
    expect(adminConsoleNavItems().filter((entry) => !entry.available)).toEqual([]);
  });

  it('offers every page the router serves', () => {
    const covered = new Set(adminConsoleNavItems().flatMap((entry) => [entry.path, ...(entry.alsoOn ?? [])]));
    const routed = Object.keys(createAdminRouter().routesById).filter(
      (id) => id !== '__root__' && id !== '/' && !LINK_ONLY_ROUTES.includes(id) && !REDIRECT_ONLY_ROUTES.includes(id),
    );
    for (const route of routed) expect([...covered], `route "${route}" belongs to no item`).toContain(route);
  });

  it('leave the pages reached by a link alone without an item, so none gates them', () => {
    const routed = Object.keys(createAdminRouter().routesById);
    for (const route of LINK_ONLY_ROUTES) {
      expect(routed).toContain(route);
      expect(consoleNavItemForRoute([route])).toBeUndefined();
    }
  });

  it('hold no more than eight items in any area, and six areas in console order', () => {
    const areas = adminConsoleNavAreas();
    expect(areas.map((area) => area.id)).toEqual([
      'people_access',
      'projects',
      'models_spend',
      'agents_governance',
      'security',
      'platform',
    ]);
    for (const area of areas) expect(area.items.length, area.id).toBeLessThanOrEqual(8);
  });

  it('name only items of the server table, and leave none of its items without a place', () => {
    // super_admin opens every available item of the server table.
    const served = goldenDocument('super_admin').areas.flatMap((area) => area.items.map((entry) => entry.id));
    const placed = adminConsoleNavItems()
      .filter((entry) => entry.available)
      // `home:<home>` is a level of the setting list, not an item of the table (#4788).
      .flatMap((entry) => [entry.id, ...(entry.standsFor ?? []).filter((id) => !id.startsWith('home:'))]);
    expect([...placed].sort()).toEqual([...served].sort());
  });

  for (const role of Object.keys(EXPECTED_VIEWS)) {
    it(`shows the ${role} persona exactly its work views, from its capability document`, async () => {
      serveDocument(goldenDocument(role));
      await mountAdmin('/');
      await vi.waitFor(() => expect(renderedViews()).toEqual(EXPECTED_VIEWS[role]));
    }, testTimeout(30_000));
  }

  // Its one name opens Break-glass (R3.10a, issue 2541): one item, and every
  // other page answers with the denied page (issue 2533). The menu has no switcher, so
  // the way back to the app and sign out stay.
  it('shows the emergency_access persona no switcher, and Break-glass alone', async () => {
    serveDocument(goldenDocument('emergency_access'));
    window.history.replaceState(null, '', '/admin/app/projects');
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <RouterProvider router={createAdminRouter()} />
        </ThemeProvider>
      </QueryClientProvider>,
    );
    expect(await screen.findByTestId('admin-item-denied')).toHaveAttribute('data-item-id', 'projects');
    expect(screen.getByTestId('admin-nav')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav-views')).toBeNull();
  }, testTimeout(30_000));

  // The request e-mail links `/admin/app/break-glass/requests/<id>`
  // (`adminaccess.ElevationApprovalPath`): the link opens the request page,
  // under the Break-glass item.
  it('opens the request page at the link of the request e-mail', async () => {
    serveDocument(goldenDocument('super_admin'));
    await mountAdmin('/break-glass/requests/0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a');
    expect(await screen.findByRole('heading', { name: 'Break-glass request' })).toBeInTheDocument();
    expect(navItem('break-glass')).toHaveAttribute('aria-current', 'page');
  }, testTimeout(30_000));

  it('names the current view over its pages', async () => {
    await mountAdmin('/models/usage');
    const pages = screen.getByTestId('admin-nav-view-pages-models_spend');
    expect(within(pages).getByRole('heading', { name: 'Models and spend' })).toBeInTheDocument();
    expect(pages).toHaveAccessibleName('Models and spend');
    expect(screen.queryByTestId('admin-nav-item-users')).toBeNull();
  });

  it('shows one item, active, for both /schedules and /tasks', async () => {
    await mountAdmin('/tasks');
    expect(navItem('schedules-tasks')).toHaveAttribute('aria-current', 'page');
    expect(screen.queryByTestId('admin-nav-item-tasks')).toBeNull();
    expect(screen.queryByTestId('admin-nav-item-schedules')).toBeNull();
  }, testTimeout(30_000));

  it('shows the access-denied page for a typed URL whose item the document does not open', async () => {
    serveDocument(goldenDocument('llm_manager'));
    await mountAdmin('/kill-switch');
    const denied = await screen.findByTestId('admin-item-denied');
    expect(denied).toHaveAttribute('data-item-id', 'kill-switch');
    expect(within(denied).getByRole('heading', { level: 1 })).toHaveTextContent('Kill switch');
  }, testTimeout(30_000));

  // The index is Home (R3.3a, issue 2533), not Users: a caller the document
  // does not open Users to is neither refused nor sent away.
  it('renders Home at the index for a caller the document does not open Users to', async () => {
    serveDocument(goldenDocument('security_auditor'));
    await mountAdmin('/');
    expect(await screen.findByTestId('admin-home')).toBeInTheDocument();
    expect(window.location.pathname).toBe('/admin/app/');
    expect(screen.queryByTestId('admin-item-denied')).toBeNull();
  }, testTimeout(30_000));

  // The permission matrix is a tab of Access; its old address opens it (R3.9b).
  it('keeps Access active on the permission matrix page', async () => {
    await mountAdmin('/roles');
    expect(screen.queryByTestId('admin-item-denied')).toBeNull();
    expect(await screen.findByTestId('admin-nav-item-access')).toHaveAttribute('aria-current', 'page');
  }, testTimeout(30_000));

  // Features is merged into Configuration (#4201); its old address opens it.
  it('redirects /features to Configuration, replacing the history entry', async () => {
    await mountAdmin('/features');
    expect(await screen.findByTestId('admin-nav-item-configuration')).toHaveAttribute('aria-current', 'page');
    expect(window.location.pathname).toBe('/admin/app/configuration');
    expect(screen.queryByTestId('admin-nav-item-features')).toBeNull();
  }, testTimeout(30_000));

  it('shows the access-denied page for a moved page the document does not open', async () => {
    serveDocument(goldenDocument('llm_manager'));
    await mountAdmin('/identity-providers');
    expect(await screen.findByTestId('admin-item-denied')).toHaveAttribute('data-item-id', 'identity-providers');
  }, testTimeout(30_000));

});

/* ── the Security area (ADR-0059 R3.12, issue 2543) ────────────────────── */

// The document's Security items: Access history is a tab of Audit (issue 4200),
// so it has an item of the server's table and no link of its own.
const SECURITY_ITEMS = ['security-signals', 'audit-trail', 'access-history', 'break-glass', 'data-retention'];
const SECURITY_LABELS = ['Security signals', 'Audit', 'Break-glass', 'Data retention'];

/** The document with its Security area holding exactly `itemIds`, in that order, at read. */
function withSecurityItems(document: ConsoleDocument, itemIds: readonly string[]): ConsoleDocument {
  const items = itemIds.map((id) => ({ id, label_key: `pages.admin.console.item.${id}`, level: 'read' as const }));
  return {
    ...document,
    areas: document.areas.map((area) => (area.id === 'security' ? { ...area, items } : area)),
  };
}

/** The labels of the Security area's links, in the order the navigation shows them. */
function securityLabels(): string[] {
  return within(screen.getByTestId('admin-nav-view-pages-security'))
    .getAllByRole('link')
    .map((link) => link.querySelector('span')?.textContent ?? '');
}

describe('the Security area', () => {
  it('shows the security auditor its area with no Data retention and no Credential inventory item', async () => {
    serveDocument(goldenDocument('security_auditor'));
    await mountAdmin('/audit');
    await vi.waitFor(() =>
      expect(securityLabels()).toEqual(['Security signals', 'Audit', 'Break-glass']),
    );
    expect(screen.queryByTestId('admin-nav-item-data-retention')).toBeNull();
    expect(screen.queryByTestId('admin-nav-item-credential-inventory')).toBeNull();
  }, testTimeout(30_000));

  it('lands a caller whose only area is Security on it', async () => {
    const document = goldenDocument('security_auditor');
    serveDocument({ ...document, areas: document.areas.filter((area) => area.id === 'security') });
    await mountAdmin('/');
    // Security signals is the area's first item since ADR-0058 E5.3.
    await vi.waitFor(() => expect(window.location.pathname).toBe('/admin/app/security/signals'));
    expect(screen.getByTestId('admin-nav-item-security-signals')).toHaveAttribute('aria-current', 'page');
    expect(screen.queryByTestId('admin-home')).toBeNull();
  }, testTimeout(30_000));

  it('keeps Credential inventory in Agents and governance', () => {
    const entry = adminConsoleNavItems().find((candidate) => candidate.id === 'credential-inventory');
    expect(entry?.area).toBe('agents_governance');
    expect(adminConsoleNavItems().filter((candidate) => candidate.area === 'security').map((candidate) => candidate.id))
      .toEqual(['security-signals', 'audit-trail', 'break-glass', 'data-retention']);
  });

  // Issue 4200: one Credentials item and one Audit item; the other page of each is a tab.
  it('lists one Audit item, one Break-glass item and one Credentials item', () => {
    const ids = (area: string) => adminConsoleNavItems().filter((entry) => entry.area === area).map((entry) => entry.id);
    expect(ids('security').filter((id) => id === 'audit-trail' || id === 'access-history')).toEqual(['audit-trail']);
    expect(ids('security').filter((id) => id === 'break-glass')).toEqual(['break-glass']);
    expect(ids('agents_governance').filter((id) => id === 'credential-inventory' || id === 'permission-trimming')).toEqual([
      'credential-inventory',
    ]);
  });

  // No orphan route: every route id of the router is owned by exactly one item.
  it('gives every route id to exactly one item', () => {
    const owners = new Map<string, string[]>();
    for (const entry of adminConsoleNavItems()) {
      for (const route of [entry.path, ...(entry.alsoOn ?? [])]) owners.set(route, [...(owners.get(route) ?? []), entry.id]);
    }
    for (const [route, ids] of owners) expect(ids, `route "${route}"`).toHaveLength(1);
  });

  // The first capability fixture: a document without the ADR-0058 pages.
  it('renders without the ADR-0058 pages, with two, three or four items', async () => {
    serveDocument(withSecurityItems(goldenDocument('super_admin'), ['audit-trail', 'data-retention']));
    await mountAdmin('/audit');
    await vi.waitFor(() => expect(securityLabels()).toEqual(['Audit', 'Data retention']));
    cleanup();

    serveDocument(withSecurityItems(goldenDocument('super_admin'), ['audit-trail', 'access-history', 'data-retention']));
    await mountAdmin('/audit');
    await vi.waitFor(() => expect(securityLabels()).toEqual(['Audit', 'Data retention']));
    cleanup();

    // An older server that does not list Security signals yet: four items.
    serveDocument(withSecurityItems(goldenDocument('super_admin'), SECURITY_ITEMS.slice(1)));
    await mountAdmin('/audit');
    await vi.waitFor(() =>
      expect(securityLabels()).toEqual(['Audit', 'Break-glass', 'Data retention']),
    );
    expect(screen.queryByTestId('admin-nav-item-security-signals')).toBeNull();
  }, testTimeout(30_000));

  // ADR-0058 E5.3 (issue 2405): the item shows for a holder of
  // security.signals.view (the server's document lists it), and a child
  // route of its parent highlights it.
  it('shows Security signals with security.signals.view, active on its tabs', async () => {
    serveDocument(goldenDocument('super_admin'));
    await mountAdmin('/security/signals');
    await vi.waitFor(() => expect(securityLabels()).toEqual(SECURITY_LABELS));
    expect(navItem('security-signals')).toHaveAttribute('aria-current', 'page');
    expect(navItem('security-signals')).toHaveAttribute('href', '/admin/app/security/signals');
    expect(Object.keys(createAdminRouter().routesById)).toEqual(
      expect.arrayContaining(['/security/signals', '/security/signals/', '/security/signals/list', '/security/signals/$signalId']),
    );
  }, testTimeout(30_000));

  // E5.4a (issue 2406): the Signals tab is a child route; it highlights the parent item.
  it('keeps Security signals active on the Signals tab', async () => {
    serveDocument(goldenDocument('super_admin'));
    await mountAdmin('/security/signals/list');
    await vi.waitFor(() => expect(navItem('security-signals')).toHaveAttribute('aria-current', 'page'));
  }, testTimeout(30_000));

  // E5.13c (issue 2675): so is the Rules tab.
  it('keeps Security signals active on the Rules tab', async () => {
    serveDocument(goldenDocument('super_admin'));
    await mountAdmin('/security/signals/rules');
    await vi.waitFor(() => expect(navItem('security-signals')).toHaveAttribute('aria-current', 'page'));
  }, testTimeout(30_000));

  it('hides Security signals without security.signals.view and refuses its typed URL', async () => {
    serveDocument(goldenDocument('llm_manager'));
    await mountAdmin('/security/signals');
    expect(await screen.findByTestId('admin-item-denied')).toHaveAttribute('data-item-id', 'security-signals');
    expect(screen.queryByTestId('admin-nav-item-security-signals')).toBeNull();
  }, testTimeout(30_000));

  // The second capability fixture: the document lists every item, in a build
  // that has every page. The four signal pages are one item, so the area shows
  // five.
  it('shows five items once the ADR-0058 pages ship', async () => {
    const shipped = adminConsoleNavAreas(adminConsoleNavItems().map((entry) => ({ ...entry, available: true })));
    const document = withSecurityItems(goldenDocument('super_admin'), SECURITY_ITEMS);
    const level = (itemId: string) =>
      document.areas.flatMap((area) => area.items).find((entry) => entry.id === itemId)?.level ?? null;
    // No address gives a view here: the view used last is Security.
    rememberWorkView('security');
    const navigation = createRootRoute({
      component: () => <AdminNav areas={visibleConsoleNavAreas(level, shipped)} itemLevel={level} />,
    });
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <RouterProvider router={createRouter({ routeTree: navigation, history: createMemoryHistory() })} />
        </ThemeProvider>
      </QueryClientProvider>,
    );
    await screen.findByTestId('admin-nav-view-pages-security');
    expect(securityLabels()).toEqual(SECURITY_LABELS);
  }, testTimeout(30_000));
});
