/**
 * The DeepWiki workspace (issue 3984): the page tree with human titles, deep
 * links to a heading, previous/next, and the keyboard.
 *
 * The link is CONTROLLED here the way the route controls it (`useWikiRouteLink`):
 * a state the harness owns, so a test can open the workspace at a link and
 * read back every link it asks for.
 */
import { useState } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { RepositoryIdentity, WikiManifest } from '@/entities/wiki';
import type { WikiLink } from '@/features/wiki-browser';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { WikiWorkspace } from './WikiWorkspace';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const WIKI_ID = 'acme--svc--main';
const IDENTITY: RepositoryIdentity = { repository: 'acme/svc', branch: null };

const MANIFEST: WikiManifest = {
  wiki_id: WIKI_ID,
  wiki_title: 'Service Wiki',
  wiki_version_id: 'v1',
  created_at: '2026-12-16T14:02:00+00:00',
  repository: 'acme/svc',
  branch: 'main',
  commit_hash: '1a2b3c4d5e6f7a8b',
  pages: [
    `${WIKI_ID}/wiki_pages/README.md`,
    `${WIKI_ID}/wiki_pages/architecture/router.md`,
    `${WIKI_ID}/wiki_pages/architecture/storage.md`,
  ],
};

const BODIES: Record<string, string> = {
  [`${WIKI_ID}/wiki_pages/README.md`]: '# Service\n\nThe overview.',
  [`${WIKI_ID}/wiki_pages/architecture/router.md`]:
    '# Router\n\n```bash\n# Not a heading\n```\n\n## `Notes` (L3-L9)\n\nSome notes.\n\n## Notes',
  [`${WIKI_ID}/wiki_pages/architecture/storage.md`]: '',
};

const STRUCTURE = {
  sections: [
    {
      section_name: 'Architecture',
      pages: [
        { page_name: 'router.md', page_content: BODIES[`${WIKI_ID}/wiki_pages/architecture/router.md`] },
        { page_name: 'storage.md', page_content: '' },
      ],
    },
  ],
};
const STRUCTURE_KEY = `${WIKI_ID}/analysis/wiki_structure_20261216_140000.json`;

function serveBucket(): void {
  server.use(
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket`, () =>
      HttpResponse.json({
        objects: [
          { key: `${WIKI_ID}/wiki_manifest_v1.json`, size_bytes: 10 },
          { key: STRUCTURE_KEY, size_bytes: 10 },
          ...(MANIFEST.pages ?? [])
            .filter((key): key is string => typeof key === 'string')
            .map((key) => ({ key, size_bytes: (BODIES[key] ?? '').length })),
        ],
      }),
    ),
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, ({ params }) => {
      const key = String(params['0']);
      if (key.endsWith('wiki_manifest_v1.json')) return HttpResponse.json(MANIFEST);
      if (key === STRUCTURE_KEY) return HttpResponse.json(STRUCTURE);
      return HttpResponse.text(BODIES[key] ?? '');
    }),
  );
}

function Harness({ initial, onChange }: { readonly initial: WikiLink; readonly onChange: (link: WikiLink) => void }) {
  const [link, setLink] = useState(initial);
  return (
    <WikiWorkspace
      projectId={'00000007-0000-4000-8001-000000000000'}
      identity={IDENTITY}
      toolkitId={'00000042-0000-4000-8001-000000000000'}
      link={link}
      onLinkChange={(next) => {
        onChange(next);
        setLink(next);
      }}
    />
  );
}

function show(initial: WikiLink = { page: null, slug: null }) {
  const onChange = vi.fn<(link: WikiLink) => void>();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <Harness initial={initial} onChange={onChange} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return onChange;
}

async function openedPage(): Promise<string | null> {
  return (await screen.findByTestId('wiki-reader')).getAttribute('data-page-id');
}

const scrolled: Element[] = [];

beforeEach(() => {
  window.localStorage.clear();
  scrolled.length = 0;
  Element.prototype.scrollIntoView = function scrollIntoView(this: Element) {
    scrolled.push(this);
  };
  configureGeneratedClient({ baseUrl: BASE });
  serveBucket();
});
afterEach(() => {
  resetGeneratedClient();
});

describe('WikiWorkspace page tree', () => {
  it('lists Overview first, then sections with titles from the structure, and marks a failed page', async () => {
    show();
    const tree = await screen.findByRole('tree');
    await waitFor(() => {
      expect(within(tree).getByText('Router')).toBeInTheDocument();
    });
    const rows = within(tree)
      .getAllByRole('treeitem')
      .map((row) => row.textContent);
    expect(rows).toEqual(['Overview', 'Architecture', 'Router', 'Storage']);
    // Not a file name or a path anywhere in the rail.
    expect(tree).not.toHaveTextContent('wiki_pages/');
    expect(within(tree).getAllByTestId('wiki-tree-page-failed')).toHaveLength(1);
    expect(screen.getByRole('treeitem', { name: 'Storage (failed)' })).toBeInTheDocument();
    expect(await openedPage()).toBe('README');
  });

  it('opens a page from the tree and puts it in the link', async () => {
    const user = userEvent.setup();
    const onChange = show();
    await user.click(await screen.findByRole('treeitem', { name: 'Router' }));
    expect(onChange).toHaveBeenLastCalledWith({ page: 'architecture/router', slug: null });
    expect(await screen.findByTestId('wiki-breadcrumb')).toHaveTextContent('Architecture › Router');
  });

  it('opens a page from the keyboard: arrows move, Enter opens', async () => {
    const user = userEvent.setup();
    const onChange = show();
    const overview = await screen.findByRole('treeitem', { name: 'Overview' });
    overview.focus();
    await user.keyboard('{ArrowDown}{ArrowDown}{Enter}');
    expect(onChange).toHaveBeenLastCalledWith({ page: 'architecture/router', slug: null });
  });

  it('filters by title, and / focuses the filter', async () => {
    const user = userEvent.setup();
    show();
    await screen.findByRole('treeitem', { name: 'Overview' });
    await user.keyboard('/');
    const filter = screen.getByTestId('wiki-tree-filter');
    expect(filter).toHaveFocus();
    await user.keyboard('stor');
    await waitFor(() => {
      expect(screen.getAllByRole('treeitem').map((row) => row.textContent)).toEqual(['Architecture', 'Storage']);
    });
  });
});

describe('WikiWorkspace deep links', () => {
  it('opens ?page=…#slug at the heading, with slugs from the whole page', async () => {
    show({ page: 'architecture/router', slug: 'notes-2' });
    expect(await openedPage()).toBe('architecture/router');
    const content = await screen.findByTestId('wiki-page-content');
    await waitFor(() => {
      expect(content.querySelectorAll('h2')[1]?.id).toBe('notes-2');
    });
    // The first "Notes" heading lost its line range and still got its slug;
    // the `# Not a heading` inside the code block took none.
    expect(content.querySelectorAll('h2')[0]?.id).toBe('notes');
    expect(content.querySelector('h1')?.id).toBe('router');
    expect(scrolled.at(-1)).toBe(content.querySelectorAll('h2')[1]);
  });

  it('walks pages with previous and next, and with [ and ]', async () => {
    const user = userEvent.setup();
    const onChange = show({ page: 'architecture/router', slug: null });
    expect(await openedPage()).toBe('architecture/router');
    await user.click(await screen.findByTestId('wiki-page-next'));
    expect(onChange).toHaveBeenLastCalledWith({ page: 'architecture/storage', slug: null });

    fireEvent.keyDown(window, { key: '[' });
    expect(onChange).toHaveBeenLastCalledWith({ page: 'architecture/router', slug: null });
    fireEvent.keyDown(window, { key: '[' });
    expect(onChange).toHaveBeenLastCalledWith({ page: 'README', slug: null });
  });

  it('leaves [ and ] alone while typing in a field', async () => {
    const onChange = show({ page: 'architecture/router', slug: null });
    await openedPage();
    const filter = screen.getByTestId('wiki-tree-filter');
    fireEvent.keyDown(filter, { key: ']' });
    expect(onChange).not.toHaveBeenCalled();
  });

  it('falls back to the first page for a link to a page the wiki does not have', async () => {
    show({ page: 'gone/away', slug: null });
    expect(await openedPage()).toBe('README');
  });
});
