/**
 * The DeepWiki page under a REAL router (issue 3984): `?page=<id>#<slug>` is
 * read from the URL by `useWikiRouteLink`, a page opened in the tree is
 * pushed onto history, and Back walks back through the pages read. Then the
 * page's header and states as the routes render them: the version menu and
 * its note, the delete confirmation, the settings drawer, Generate, and the
 * empty, failed and capability-off states.
 *
 * The other suites here render `DeepWiki` without a router, so the hook that
 * connects it to the URL ran in none of them.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRouter,
  type AnyRouter,
  type RouterHistory,
} from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { RepositoryIdentity, ToolkitSettings, WikiManifest } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { server } from '@/test/setup';

import { DeepWiki } from './DeepWiki';
import { useWikiRouteLink } from './useWikiRouteLink';

const BASE = 'http://elitea.test/api/v2';
const LIST_ROUTE = `${BASE}/artifacts/objects/:projectId/:bucket`;
const OBJECT_ROUTE = `${BASE}/artifacts/objects/:projectId/:bucket/*`;
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const PROJECT_ID = '00000007-0000-4000-8001-000000000000';
const TOOLKIT_ID = '00000042-0000-4000-8001-000000000000';
const WIKI_ID = 'acme--svc--main';
const IDENTITY: RepositoryIdentity = { repository: 'acme/svc', branch: null };
const SETTINGS: ToolkitSettings = { repository: 'acme/svc', branch: 'main' };
const TOOLKIT = { id: '00000042-0000-4000-8001-000000000000', name: 'Svc wiki', type: 'wikis', settings: SETTINGS };

const PAGES = [
  `${WIKI_ID}/wiki_pages/README.md`,
  `${WIKI_ID}/wiki_pages/architecture/router.md`,
  `${WIKI_ID}/wiki_pages/architecture/storage.md`,
];
const BODIES: Record<string, string> = {
  [PAGES[0] ?? '']: '# Service\n\nThe overview.',
  [PAGES[1] ?? '']: '# Router\n\nRoutes requests.',
  [PAGES[2] ?? '']: '# Storage\n\n## Notes\n\nKeeps data.',
};

const OLD: WikiManifest = {
  wiki_id: WIKI_ID,
  wiki_title: 'Service Wiki',
  wiki_version_id: 'v1',
  created_at: '2026-12-15T09:05:00+00:00',
  repository: 'acme/svc',
  branch: 'main',
  commit_hash: 'aaaaaaaa11112222',
  pages: PAGES,
};
const NEW: WikiManifest = {
  ...OLD,
  wiki_version_id: 'v2',
  created_at: '2026-12-16T14:02:00+00:00',
  commit_hash: '1a2b3c4d5e6f7a8b',
};

function serveBucket(manifests: readonly WikiManifest[]): void {
  const manifestKey = (m: WikiManifest) => `${WIKI_ID}/wiki_manifest_${m.wiki_version_id ?? ''}.json`;
  server.use(
    http.get(LIST_ROUTE, () =>
      HttpResponse.json({
        objects: [
          ...manifests.map((m) => ({ key: manifestKey(m), size_bytes: 10 })),
          ...PAGES.map((key) => ({ key, size_bytes: (BODIES[key] ?? '').length })),
        ],
      }),
    ),
    http.get(OBJECT_ROUTE, ({ params }) => {
      const key = String(params['0']);
      const manifest = manifests.find((m) => manifestKey(m) === key);
      if (manifest !== undefined) return HttpResponse.json(manifest);
      return HttpResponse.text(BODIES[key] ?? '');
    }),
  );
}

/** The route component: the page with its link taken from the URL, as both DeepWiki routes do. */
function RoutedDeepWiki() {
  const { link, onLinkChange } = useWikiRouteLink();
  return (
    <DeepWiki
      projectId={PROJECT_ID}
      identity={IDENTITY}
      toolkitId={TOOLKIT_ID}
      settings={SETTINGS}
      toolkit={TOOLKIT}
      link={link}
      onLinkChange={onLinkChange}
    />
  );
}

function show(url = '/'): { router: AnyRouter; history: RouterHistory } {
  const history = createMemoryHistory({ initialEntries: [url] });
  const router = createRouter({ routeTree: createRootRoute({ component: RoutedDeepWiki }), history });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return { router, history };
}

async function openedPage(id: string): Promise<void> {
  await waitFor(() => {
    expect(screen.getByTestId('wiki-reader')).toHaveAttribute('data-page-id', id);
  });
}

const scrolled: Element[] = [];

beforeEach(() => {
  window.localStorage.clear();
  scrolled.length = 0;
  Element.prototype.scrollIntoView = function scrollIntoView(this: Element) {
    scrolled.push(this);
  };
  configureGeneratedClient({ baseUrl: BASE });
  serveBucket([OLD, NEW]);
});
afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

describe('DeepWiki routing', () => {
  it('opens the page and heading the URL names', async () => {
    show('/?page=architecture/storage#notes');
    await openedPage('architecture/storage');
    await waitFor(() => {
      expect(scrolled.at(-1)?.id).toBe('notes');
    });
    expect(screen.getByTestId('wiki-breadcrumb')).toHaveTextContent('Architecture › Storage');
  });

  it('pushes a page opened in the tree onto history, and Back returns to the one before', async () => {
    const user = userEvent.setup();
    const { router, history } = show('/?page=architecture/router');
    await openedPage('architecture/router');

    await user.click(await screen.findByRole('treeitem', { name: 'Storage' }));
    await openedPage('architecture/storage');
    expect(router.state.location.search).toMatchObject({ page: 'architecture/storage' });
    expect(router.state.location.hash).toBe('');

    history.back();
    await openedPage('architecture/router');
  });

  it('walks to the next page from the pager and writes it into the URL', async () => {
    const user = userEvent.setup();
    const { router } = show('/?page=architecture/router');
    await openedPage('architecture/router');
    await user.click(screen.getByTestId('wiki-page-next'));
    await openedPage('architecture/storage');
    expect(router.state.location.search).toMatchObject({ page: 'architecture/storage' });
  });

  it('opens the first page when the URL names none', async () => {
    show('/');
    await openedPage('README');
  });
});

describe('DeepWiki header', () => {
  it('shows the open version in the meta line and lists every version', async () => {
    const user = userEvent.setup();
    show('/');
    const meta = await screen.findByTestId('wiki-header-meta');
    // The newest version opens by default.
    expect(meta).toHaveTextContent('acme/svc · main@1a2b3c4d');
    // The overview (README) is not counted: the count is of the generated pages.
    expect(meta).toHaveTextContent('2 pages');

    await user.click(screen.getByTestId('wiki-version-picker'));
    const options = await screen.findAllByTestId('wiki-version-option');
    expect(options.map((option) => option.textContent)).toEqual([
      expect.stringContaining('(Latest)'),
      expect.stringContaining('aaaaaaaa'),
    ]);
    expect(screen.queryByTestId('wiki-version-note')).toBeNull();

    await user.click(options[1] as HTMLElement);
    await waitFor(() => {
      expect(screen.getByTestId('wiki-header-meta')).toHaveTextContent('main@aaaaaaaa');
    });
  });

  it('confirms a delete with a warning that every version goes', async () => {
    const user = userEvent.setup();
    show('/');
    await screen.findByTestId('wiki-header-meta');
    await user.click(screen.getByTestId('wiki-header-menu'));
    await user.click(await screen.findByTestId('wiki-delete'));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByTestId('wiki-delete-all-versions')).toBeInTheDocument();
    expect(dialog).toHaveTextContent('Service Wiki');
  });

  it('opens the settings drawer from the menu', async () => {
    const user = userEvent.setup();
    show('/');
    await screen.findByTestId('wiki-header-meta');
    await user.click(screen.getByTestId('wiki-header-menu'));
    await user.click(await screen.findByTestId('wiki-settings-toggle'));
    expect(await screen.findByTestId('wiki-settings-drawer')).toContainElement(
      screen.getByTestId('wiki-settings-panel'),
    );
  });

  it('offers Regenerate, with the options in the ▾ popover, and no generation panel', async () => {
    const user = userEvent.setup();
    show('/');
    await screen.findByTestId('wiki-header-meta');
    // A wiki exists: the primary is Regenerate. Nothing generation-shaped is
    // on the page until asked for (issue 3989).
    await waitFor(() => {
      expect(screen.getByTestId('wiki-generate')).toHaveTextContent('Regenerate');
    });
    expect(screen.queryByTestId('wiki-generation-status')).toBeNull();
    const options = screen.getByTestId('wiki-generate-options');
    expect(options).toHaveAttribute('aria-expanded', 'false');
    await user.click(options);
    expect(options).toHaveAttribute('aria-expanded', 'true');
    const popover = await screen.findByTestId('wiki-generate-popover');
    expect(within(popover).getByRole('group', { name: 'Planner' })).toBeInTheDocument();
    expect(within(popover).getByText('Skip tests')).toBeInTheDocument();
    expect(within(popover).getByTestId('wiki-slots')).toBeInTheDocument();
  });
});

describe('DeepWiki states', () => {
  it('with no wiki, shows the hero: the empty state and one Generate', async () => {
    serveBucket([]);
    show('/');
    expect(await screen.findByText(/No wiki has been generated/)).toBeInTheDocument();
    const hero = screen.getByTestId('wiki-hero');
    expect(hero).toHaveAttribute('data-state', 'empty');
    expect(within(hero).getByTestId('wiki-generate')).toHaveTextContent('Generate wiki');
    // ONE primary Generate: the header has none while the hero is up.
    expect(screen.getAllByTestId('wiki-generate')).toHaveLength(1);
    expect(screen.queryByRole('tree')).toBeNull();
  });

  it('reports a listing that failed', async () => {
    server.use(http.get(LIST_ROUTE, () => HttpResponse.json({ error: 'boom' }, { status: 500 })));
    show('/');
    expect(await screen.findByText('The wikis for this project could not be loaded.')).toBeInTheDocument();
  });

  it('renders nothing where the backend does not serve DeepWiki', () => {
    setBackendCapabilityForTests('deepwiki', false);
    const { container } = render(<DeepWiki projectId={PROJECT_ID} identity={IDENTITY} />);
    expect(container).toBeEmptyDOMElement();
  });
});
