import { QueryClient } from '@tanstack/react-query';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getListProjectsQueryKey } from '@/shared/api/generated/applications/applications';
import { getListProjectsMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { getGetCurrentAuthorQueryKey } from '@/shared/api/generated/social/social';
import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { getGetCurrentAuthorMockHandler } from '@/shared/api/generated/social/social.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { BRAND_PACK_GLOBAL, DEFAULT_BRAND_PACK } from '@/shared/brand';
import { installWebStorageShim } from '@/test/webstorage';
import { server } from '@/test/setup';

installWebStorageShim();

import { AppShell } from '../ui/AppShell';
import { useSelectedProjectStore } from '../model/selectedProject.store';
import { useSidebarCollapsedStore } from '@/widgets/sidebar';
import { renderWithNavigation } from './testHarness';
import { testTimeout } from '@/test/timeouts';

/** Default author fixture: a real `personal_project_id` distinct from every entry `getListProjectsMockHandler` returns below, so R1 tests can tell "personal project" apart from "first project in the list". */
function authorHandler(personalProjectId = '00000099-0000-4000-8001-000000000000') {
  return getGetCurrentAuthorMockHandler({
    id: 'user-1',
    name: 'Test User',
    email: 'test@example.com',
    avatar: '',
    description: '',
    personal_project_id: personalProjectId,
  });
}

/** One `ProjectWithGroups` row: the eight keys `internal/api/v2/projects/handler.go` marshals. */
function projectRow(id: string, name: string) {
  return {
    id: `${String(id).padStart(8, '0')}-0000-4000-8001-000000000000`,
    name,
    owner_id: '00000001-0000-4000-8001-000000000000',
    plugins: [],
    keycloak_groups: {},
    create_success: true,
    suspended: false,
    groups: [],
  };
}

/**
 * The project list with project 2 under the legacy reserved personal-project
 * storage name (`project_user_<uid>`).
 *
 * `orderedProjectOptions` substitutes the user-facing "Private" only for a row
 * that still carries that reserved name — an ordinary project name is never
 * overwritten, however `personal_project_id` came to address it — so a test
 * about the substitution has to serve the name the substitution exists for.
 */
function reservedNamePersonalProjectHandler() {
  return getListProjectsMockHandler([projectRow('00000011-0000-4000-8001-000000000000', 'Public'), projectRow('00000002-0000-4000-8001-000000000000', 'project_user_00000003-0000-4000-8001-000000000000')]);
}

/**
 * A client whose cache ALREADY holds the two answers the shell is built from,
 * so the shell's first commit has both — the remount shape, not the cold-load
 * shape. `eliteaFetch` resolves the `{data, status, headers}` envelope
 * (`shared/api/generated/mutator.ts`), which is what both hooks read through,
 * so the seeded value has to be that envelope and not the bare body.
 *
 * The personal project (99) is in the list under the legacy reserved storage
 * name, so `orderedProjectOptions` renames it to the user-facing "Private" —
 * the name the auto-select effect then persists.
 */
function warmQueryClient(): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(getGetCurrentAuthorQueryKey(), {
    data: {
      id: 'user-1',
      name: 'Test User',
      email: 'test@example.com',
      avatar: '',
      description: '',
      personal_project_id: '00000099-0000-4000-8001-000000000000',
    },
    status: 200,
    headers: new Headers(),
  });
  client.setQueryData(getListProjectsQueryKey('00000011-0000-4000-8001-000000000000'), {
    data: [projectRow('00000011-0000-4000-8001-000000000000', 'Public'), projectRow('00000002-0000-4000-8001-000000000000', 'Acme'), projectRow('00000099-0000-4000-8001-000000000000', 'project_user_00000003-0000-4000-8001-000000000000')],
    status: 200,
    headers: new Headers(),
  });
  return client;
}

beforeEach(() => {
  resetConfigForTests();
  vi.stubEnv('VITE_SERVER_URL', 'https://elitea.example');
  vi.stubEnv('VITE_BASE_URI', '/app/');
  vi.stubEnv('VITE_PUBLIC_PROJECT_ID', '00000011-0000-4000-8001-000000000000');
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  window.localStorage.clear();
  window.sessionStorage.clear();
  useSelectedProjectStore.setState({ project: null });
  useSidebarCollapsedStore.setState({ collapsed: false });
  server.use(
    // The wire body is ProjectWithGroups: internal/api/v2/projects/handler.go
    // marshals these eight keys and no `status` field.
    getListProjectsMockHandler([
      {
        id: '00000011-0000-4000-8001-000000000000',
        name: 'Public',
        owner_id: '00000001-0000-4000-8001-000000000000',
        plugins: [],
        keycloak_groups: {},
        create_success: true,
        suspended: false,
        groups: [],
      },
      {
        id: '00000002-0000-4000-8001-000000000000',
        name: 'Acme',
        owner_id: '00000001-0000-4000-8001-000000000000',
        plugins: [],
        keycloak_groups: {},
        create_success: true,
        suspended: false,
        groups: [],
      },
    ]),
    getPermissionListMockHandler([{ name: 'models.chat.folders.get', enabled: true }]),
    authorHandler(),
    // The sidebar's chat list, its budget chip and the support assistant
    // probe all ask at mount; the strict server refuses anything unhandled.
    http.get('*/elitea_core/folder/prompt_lib/:projectId', () => HttpResponse.json({ pinned: { conversations: [] }, folders: [], date_groups: [], total_folders: 0 })),
    http.get('*/elitea_core/project_budget/prompt_lib/:projectId/budget', () => HttpResponse.json({}, { status: 404 })),
    http.get('*/support_assistant/config/', () => HttpResponse.json({}, { status: 404 })),
  );
});

/** The Workshop group (agents … MCPs) is closed until opened; open it so its rows are on screen. */
function openWorkshop(): void {
  const toggle = screen.getByTestId('shell-elitea-workshop').querySelector('[aria-expanded]');
  if (toggle !== null && toggle.getAttribute('aria-expanded') !== 'true') fireEvent.click(toggle);
}

afterEach(() => {
  vi.unstubAllEnvs();
  resetConfigForTests();
  resetGeneratedClient();
});

describe('AppShell', () => {
  /** The maintenance state `platform_settings` publishes for this caller. */
  function maintenanceHandler(maintenance: {
    enabled: boolean;
    title: string;
    message: string;
    bypass: boolean;
  }) {
    return http.get('*/elitea_core/platform_settings/prompt_lib', () =>
      HttpResponse.json({ chat_enabled: true, maintenance }),
    );
  }

  // A maintenance window replaces the WHOLE shell for a user the API is
  // refusing — sidebar included. Rendering the product around the splash would
  // leave every control looking usable over an API answering 503 to all of
  // them, which is the confusion the splash exists to remove.
  it('replaces the shell with the splash during a maintenance window', async () => {
    server.use(
      maintenanceHandler({
        enabled: true,
        title: 'Scheduled upgrade',
        message: 'Back at 14:00 UTC.',
        bypass: false,
      }),
    );
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );

    expect(await screen.findByTestId('maintenance-splash')).toBeInTheDocument();
    expect(screen.queryByText('page content')).toBeNull();
    expect(screen.queryByTestId('sidebar-collapse-toggle')).toBeNull();
  });

  // …and NOT for an administrator, who is the one person who has to be able to
  // reach the admin panel and end the window. `bypass` is resolved by the
  // server from the same permission the middleware admits on; this widget
  // honours it rather than repeating the rule.
  it('leaves the product intact for a caller the server marks as exempt', async () => {
    server.use(
      maintenanceHandler({
        enabled: true,
        title: 'Scheduled upgrade',
        message: 'Back at 14:00 UTC.',
        bypass: true,
      }),
    );
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );

    expect(await screen.findByText('page content')).toBeInTheDocument();
    expect(screen.queryByTestId('maintenance-splash')).toBeNull();
  });

  it('renders the sidebar and the page content together', async () => {
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    expect(screen.getByText('page content')).toBeInTheDocument();
    expect(screen.getByTestId('sidebar-collapse-toggle')).toBeInTheDocument();
  });

  // R1 regression: the old app (`settings.js`'s `authorDetails.matchFulfilled`
  // extraReducer) defaults an unselected project to the CALLER'S OWN
  // personal/private project, never to the first entry of the public/shared
  // project list — even when that first entry (`id: 11`, 'Public') would
  // sort ahead of the personal one in `useProjectOptions`' ordering.
  // The default fixture's `personal_project_id` ('00000099-0000-4000-8001-000000000000') is deliberately absent
  // from the project list, so this exercises the FALLBACK name specifically.
  it("auto-selects the caller's own personal project, not the first public-pinned project in the list", async () => {
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    await waitFor(() => {
      expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000099-0000-4000-8001-000000000000', name: 'Private' });
    });
    expect(window.localStorage.getItem('el.project.id')).toBe('00000099-0000-4000-8001-000000000000');
    expect(window.localStorage.getItem('el.project.name')).toBe('Private');
  });

  it("renders the caller's personal project under the user-facing Private name", async () => {
    server.use(reservedNamePersonalProjectHandler(), authorHandler('00000002-0000-4000-8001-000000000000'));
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    await waitFor(() => {
      expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000002-0000-4000-8001-000000000000', name: 'Private' });
    });
    expect(window.localStorage.getItem('el.project.name')).toBe('Private');
    expect(await screen.findByRole('button', { name: /Project:\s*Private/ })).toBeInTheDocument();
  });

  it('replaces a persisted internal project name with the user-facing name', async () => {
    server.use(reservedNamePersonalProjectHandler(), authorHandler('00000002-0000-4000-8001-000000000000'));
    window.localStorage.setItem('el.project.id', '00000002-0000-4000-8001-000000000000');
    window.localStorage.setItem('el.project.name', 'project_user_00000003-0000-4000-8001-000000000000');
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    await waitFor(() => {
      expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000002-0000-4000-8001-000000000000', name: 'Private' });
    });
    expect(window.localStorage.getItem('el.project.name')).toBe('Private');
  });

  /*
   * `resolvePersonalProjectID` (elitea-main's social handler) answers the
   * lowest-id project the caller holds a role in when they have no
   * `project_user_<uid>` project yet, so `personal_project_id` routinely
   * addresses an ORDINARY TEAM PROJECT. Overwriting that project's name with
   * "Private" is what made the switcher, the analytics header and the
   * share-link reload all report the wrong project (journeys 2, 6, 7, 24).
   */
  it("keeps an ordinary project's own name when personal_project_id addresses it", async () => {
    server.use(authorHandler('00000002-0000-4000-8001-000000000000'));
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    await waitFor(() => {
      expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000002-0000-4000-8001-000000000000', name: 'Acme' });
    });
    expect(window.localStorage.getItem('el.project.name')).toBe('Acme');
    expect(await screen.findByRole('button', { name: /Project:\s*Acme/ })).toBeInTheDocument();
  });

  it('does not auto-select any project until the personal-project signal (GET /social/author) resolves', async () => {
    server.use(authorHandler(''));
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    expect(screen.getByText('page content')).toBeInTheDocument();
    expect(useSelectedProjectStore.getState().project).toBeNull();
  });

  it('sets document.title from the selected (personal) project once one is known', async () => {
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    await waitFor(() => {
      expect(document.title).toContain('Private');
    });
  });

  /**
   * The brand pack's `product.name` must reach `document.title` (JRNY-030's
   * "product name comes from the pack", issue #136 C). Before channel C was
   * wired the product name appeared in exactly one place — the static
   * `<title>Elitea</title>` in `index.html` — and the first route change
   * overwrote it, so nothing observable was ever pack-driven.
   *
   * Asserted against a SERVED pack with a distinct name, not the literal
   * "Elitea": the compiled default carries that same name, so a literal
   * assertion would pass with channel C entirely unwired.
   */
  it("appends the SERVED brand pack's product name to document.title", async () => {
    (window as unknown as Record<string, unknown>)[BRAND_PACK_GLOBAL] = {
      ...DEFAULT_BRAND_PACK,
      id: 'autotest-title',
      product: { name: 'Contoso Cloud', shortName: 'Contoso' },
    };

    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );

    // Both halves in ONE waitFor: the product name lands on the first paint
    // while the project is still resolving, so waiting on it alone would
    // resolve early and the project assertion below would race.
    await waitFor(() => {
      expect(document.title).toContain('Contoso Cloud');
      // The project half of the title is preserved, not replaced.
      expect(document.title).toContain('Private');
    });

    delete (window as unknown as Record<string, unknown>)[BRAND_PACK_GLOBAL];
  });

  it('prefers a previously-persisted project selection over the auto-picked default', async () => {
    window.localStorage.setItem('el.project.id', '00000002-0000-4000-8001-000000000000');
    window.localStorage.setItem('el.project.name', 'Acme');
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    await waitFor(() => {
      expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000002-0000-4000-8001-000000000000', name: 'Acme' });
    });
  });

  /*
   * THE SAME RULE, ON A SHELL THAT MOUNTS WITH BOTH LISTS ALREADY ANSWERED.
   *
   * The test above proves the stored selection wins on a COLD load, where the
   * author query and the project list are still in flight when the shell first
   * commits, so the auto-select effect returns early on `projectsLoading` and
   * only ever sees `project` after the hydration effect's re-render.
   *
   * That is not the only way the shell mounts. On a remount — a warm
   * react-query cache — both lists are answered in the FIRST commit, and the
   * two effects then run in the same passive-effect flush: hydration reads
   * `el.project.*` and calls `setProject`, and the auto-select effect, which
   * was rendered with `project === null` and cannot see that call, ran next.
   * It selected the personal project over the restored one and overwrote
   * `el.project.*` with it, so the overwrite survived the reload as well.
   *
   * The E2E suite met this as "the persona is in Private, not Default
   * Project": the storage state names project 1, the persona owns a personal
   * project since sign-in provisions one, and the journeys that assert a
   * project-1 screen failed on the project they were photographed in.
   */
  it('keeps a stored, still-valid selection when both lists are already answered at mount', async () => {
    window.localStorage.setItem('el.project.id', '00000002-0000-4000-8001-000000000000');
    window.localStorage.setItem('el.project.name', 'Acme');

    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
      { queryClient: warmQueryClient() },
    );

    await waitFor(() => {
      expect(screen.getByText('page content')).toBeInTheDocument();
    });
    // Not a one-shot read: the clobber this covers happens in the flush AFTER
    // the hydration effect, so a value asserted too early passes either way.
    await waitFor(() => {
      expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000002-0000-4000-8001-000000000000', name: 'Acme' });
    });
    expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000002-0000-4000-8001-000000000000', name: 'Acme' });
    // The storage keys are the half that survives a reload, so they are
    // asserted separately from the store.
    expect(window.localStorage.getItem('el.project.id')).toBe('00000002-0000-4000-8001-000000000000');
  });

  it('falls back to the personal project when nothing is stored and both lists are already answered', async () => {
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
      { queryClient: warmQueryClient() },
    );

    await waitFor(() => {
      expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000099-0000-4000-8001-000000000000', name: 'Private' });
    });
  });

  it('falls back to the personal project when the stored id is not in the list the server returns', async () => {
    // A project that was deleted, or that belongs to another deployment: the
    // id is stored and it names nothing this session can open.
    window.localStorage.setItem('el.project.id', '4242');
    window.localStorage.setItem('el.project.name', 'Gone');

    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
      { queryClient: warmQueryClient() },
    );

    await waitFor(() => {
      expect(useSelectedProjectStore.getState().project).toEqual({ id: '00000099-0000-4000-8001-000000000000', name: 'Private' });
    });
  });

  // R4 regression: old app (`MainSidebar.jsx` line 42 / `MainPanel.jsx` line
  // 19) hides the sidebar entirely and full-bleeds the main content on the
  // `/onboarding` route for a caller with no personal project yet.
  it('hides the sidebar on the onboarding route when the caller has no personal project yet', async () => {
    server.use(authorHandler(''));
    await renderWithNavigation(
      <AppShell>
        <div>onboarding content</div>
      </AppShell>,
      { initialPath: '/onboarding' },
    );
    expect(screen.getByText('onboarding content')).toBeInTheDocument();
    expect(screen.queryByTestId('sidebar-collapse-toggle')).not.toBeInTheDocument();
  });

  it('still renders the sidebar on the onboarding route once the caller has a personal project', async () => {
    await renderWithNavigation(
      <AppShell>
        <div>onboarding content</div>
      </AppShell>,
      { initialPath: '/onboarding' },
    );
    await waitFor(() => {
      expect(screen.getByTestId('sidebar-collapse-toggle')).toBeInTheDocument();
    });
  });

  it('renders the sidebar (unaffected) on a non-onboarding route regardless of the personal-project signal', async () => {
    server.use(authorHandler(''));
    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );
    expect(screen.getByTestId('sidebar-collapse-toggle')).toBeInTheDocument();
  });

  /*
   * DEFECT this pins. On the very first login the browser asks for everything
   * at mount, and `GET /social/author` is the only request that WAITS for
   * provisioning. The project list and the permission list are therefore
   * answered against a user who has no personal project yet, and both come
   * back empty. Nothing re-asked: `staleTime` is 30s and both queries had
   * SUCCEEDED, so the shell opened on "Project: No projects" with every
   * permission-gated nav row missing — Chats, Toolkits & Indexes, MCPs,
   * Artifacts — until the user reloaded the page. (Credentials is in the
   * account menu now, not on the rail.)
   *
   * Both handlers below answer empty ONCE and then the real thing, which is
   * the sequence the server actually produces. A test whose handlers answered
   * the same thing every time could not tell a re-read from a first read.
   */
  it('re-reads the project and permission lists when provisioning lands after them', async () => {
    let projectCalls = 0;
    let permissionCalls = 0;
    server.use(
      http.get('*/projects/project/default/:publicProjectId', () => {
        projectCalls += 1;
        return HttpResponse.json(projectCalls === 1 ? [] : [projectRow('00000011-0000-4000-8001-000000000000', 'Public'), projectRow('00000002-0000-4000-8001-000000000000', 'Acme')]);
      }),
      http.get('*/auth/permissions/prompt_lib/:projectId', () => {
        permissionCalls += 1;
        return HttpResponse.json(
          permissionCalls === 1
            ? []
            : [
                { name: 'models.chat.folders.get', enabled: true },
                { name: 'models.applications.tools.list', enabled: true },
                { name: 'configuration.artifacts.artifacts.view', enabled: true },
              ],
        );
      }),
      authorHandler('00000002-0000-4000-8001-000000000000'),
    );

    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );

    // The switcher names the SELECTED project by finding it in the list, so
    // the stale empty list is what made it read "No projects" beside a
    // perfectly good selection.
    expect(await screen.findByRole('button', { name: /Project:\s*Acme/ })).toBeInTheDocument();
    expect(screen.queryByText('No projects')).not.toBeInTheDocument();

    // The nav rows the empty permission answer had dropped.
    expect(await screen.findByText('Chats')).toBeInTheDocument();
    openWorkshop();
    expect(await screen.findByText('Toolkits & Indexes')).toBeInTheDocument();
    expect(screen.getByText('MCPs')).toBeInTheDocument();
    expect(screen.getByText('Artifacts')).toBeInTheDocument();
  });

  /*
   * DEFECT this pins, and it is the one that shipped. The test above fixes the
   * project list while the AUTHOR query answers correctly at once. On the real
   * first login it does not: the SPA sends two `/social/author` requests at
   * boot, and only the one that starts provisioning waits for it. Measured
   * verbatim on the standalone stack, both inside the same second:
   *
   *   GET /api/v2/social/author/  ->  "personal_project_id":"00000005-0000-4000-8001-000000000000"
   *   GET /api/v2/social/author   ->  "personal_project_id":""
   *
   * The shell reads the second. `""` is not an error, so nothing retried, and
   * the auto-select effect — which refuses to select while no project is named
   * — never ran. The settle hook above waited for a selection that could not
   * happen, so neither list was ever re-read: "Project: No projects" and a nav
   * missing every permission-gated row, until the user reloaded the page.
   *
   * The whole sequence is served here, in the order the server produces it.
   */
  it(
    'settles the shell when the first author answer names no project yet',
    { timeout: testTimeout(30_000) },
    async () => {
      let authorCalls = 0;
      let projectCalls = 0;
      let permissionCalls = 0;
      server.use(
        http.get('*/social/author', () => {
          authorCalls += 1;
          return HttpResponse.json({
            id: 'user-1',
            name: 'Test User',
            email: 'test@example.com',
            avatar: '',
            description: '',
            // Provisioning is still running on the first read, exactly as the
            // server answers it.
            personal_project_id: authorCalls === 1 ? '' : '00000002-0000-4000-8001-000000000000',
          });
        }),
        http.get('*/projects/project/default/:publicProjectId', () => {
          projectCalls += 1;
          return HttpResponse.json(projectCalls === 1 ? [] : [projectRow('00000011-0000-4000-8001-000000000000', 'Public'), projectRow('00000002-0000-4000-8001-000000000000', 'Acme')]);
        }),
        http.get('*/auth/permissions/prompt_lib/:projectId', () => {
          permissionCalls += 1;
          return HttpResponse.json(
            permissionCalls === 1
              ? []
              : [
                  { name: 'models.chat.folders.get', enabled: true },
                  { name: 'models.applications.tools.list', enabled: true },
                  { name: 'configuration.artifacts.artifacts.view', enabled: true },
                ],
          );
        }),
      );

      await renderWithNavigation(
        <AppShell>
          <div>page content</div>
        </AppShell>,
      );

      // The state the user was left in, permanently, before this fix.
      expect(await screen.findByText('No projects')).toBeInTheDocument();

      // …and the state they reach WITHOUT reloading the page.
      expect(await screen.findByRole('button', { name: /Project:\s*Acme/ }, { timeout: 20_000 })).toBeInTheDocument();
      expect(screen.queryByText('No projects')).not.toBeInTheDocument();
      expect(await screen.findByText('Chats', undefined, { timeout: 20_000 })).toBeInTheDocument();
      openWorkshop();
      expect(await screen.findByText('Toolkits & Indexes')).toBeInTheDocument();
      expect(screen.getByText('MCPs')).toBeInTheDocument();
      expect(screen.getByText('Artifacts')).toBeInTheDocument();

      // The author query is what had to be asked again; the two lists follow
      // from its answer.
      expect(authorCalls).toBeGreaterThan(1);
      expect(projectCalls).toBeGreaterThan(1);
    },
  );

  /* The retry is for the race, not for every page load: an ordinary login
     already lists the personal project, and paying two extra requests on each
     of those would be a fix that costs more than the defect. */
  it('asks for neither list a second time when the first answer already carries the personal project', async () => {
    let projectCalls = 0;
    server.use(
      http.get('*/projects/project/default/:publicProjectId', () => {
        projectCalls += 1;
        return HttpResponse.json([projectRow('00000011-0000-4000-8001-000000000000', 'Public'), projectRow('00000002-0000-4000-8001-000000000000', 'Acme')]);
      }),
      getPermissionListMockHandler([{ name: 'models.chat.folders.get', enabled: true }]),
      authorHandler('00000002-0000-4000-8001-000000000000'),
    );

    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );

    expect(await screen.findByRole('button', { name: /Project:\s*Acme/ })).toBeInTheDocument();
    await waitFor(() => expect(projectCalls).toBe(1));
  });

  /* ── the budget warning banner (issue 312) ─────────────────────────────
   *
   * COMPOSITION ROOT. BudgetWarningBanner has its own file of tests, and every
   * one of them would pass with the component composed into nothing: the unit
   * suite is blind to a widget that is never mounted, which is the class #597
   * records. This asserts the shell mounts it AND hands it the selected
   * project, because a banner given the wrong project id would read a budget
   * that is not the one on screen.
   */
  it('mounts the budget warning banner for the SELECTED project', async () => {
    const asked: string[] = [];
    server.use(
      http.get('*/elitea_core/project_budget/prompt_lib/:projectId/budget', ({ params }) => {
        asked.push(String(params['projectId']));
        return HttpResponse.json({
          limit_source: 'explicit',
          enabled: true,
          warning_pct: 80,
          percent_used: 91,
          warning_active: true,
          spend_available: true,
          period: 'August 2026',
          period_start: '2026-08-01',
          period_end: '2026-08-31',
          resets_at: '2026-09-01T00:00:00Z',
        });
      }),
      authorHandler('00000002-0000-4000-8001-000000000000'),
    );

    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );

    expect(await screen.findByTestId('budget-warning-banner')).toHaveTextContent(
      'Budget warning: Acme has reached 91% of its monthly budget.',
    );
    // The id it read is the selected project's, not the public one.
    expect(asked).toContain('00000002-0000-4000-8001-000000000000');
    expect(asked).not.toContain('00000011-0000-4000-8001-000000000000');
  });

  // The shell must not carry a banner for a project that is not over its
  // threshold. A banner everyone sees is a banner nobody reads.
  it('renders no budget banner while the project is under its threshold', async () => {
    server.use(
      http.get('*/elitea_core/project_budget/prompt_lib/:projectId/budget', () =>
        HttpResponse.json({
          limit_source: 'explicit',
          enabled: true,
          warning_pct: 80,
          percent_used: 12,
          warning_active: false,
          spend_available: true,
          period: 'August 2026',
          period_start: '2026-08-01',
          period_end: '2026-08-31',
          resets_at: '2026-09-01T00:00:00Z',
        }),
      ),
      authorHandler('00000002-0000-4000-8001-000000000000'),
    );

    await renderWithNavigation(
      <AppShell>
        <div>page content</div>
      </AppShell>,
    );

    await screen.findByText('page content');
    await waitFor(() =>
      expect(screen.queryByTestId('budget-warning-banner')).not.toBeInTheDocument(),
    );
  });
});
