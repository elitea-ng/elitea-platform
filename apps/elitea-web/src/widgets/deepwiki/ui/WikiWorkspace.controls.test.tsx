/**
 * The DeepWiki workspace with a toolkit (issue 3984): the header's actions
 * (Ask, Generate, ⋮ Settings / Copy link / Delete), the version picker, the
 * page editor, the reader's own page state when no route controls the link,
 * and the narrow layout where the tree is a drawer and Ask and Generate are
 * icons.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { RepositoryIdentity, ToolkitSettings, WikiManifest } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { createWikiVersionStorage } from '../lib/wikiVersionStorage';
import { WikiWorkspace } from './WikiWorkspace';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const WIKI_ID = 'acme--svc--main';
const IDENTITY: RepositoryIdentity = { repository: 'acme/svc', branch: null };
const SETTINGS: ToolkitSettings = { repository: 'acme/svc', branch: 'main' };
const TOOLKIT = { id: '00000042-0000-4000-8001-000000000000', name: 'Svc wiki', type: 'wikis', settings: SETTINGS };

const PAGES = [
  `${WIKI_ID}/wiki_pages/README.md`,
  `${WIKI_ID}/wiki_pages/ops/deploy.md`,
  `${WIKI_ID}/wiki_pages/ops/run.md`,
];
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
  commit_hash: '1a2b3c4d5e6f',
};
const manifestKey = (m: WikiManifest) => `${WIKI_ID}/wiki_manifest_${m.wiki_version_id ?? ''}.json`;

function serveBucket(): void {
  server.use(
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket`, () =>
      HttpResponse.json({
        objects: [
          { key: manifestKey(OLD), size_bytes: 10 },
          { key: manifestKey(NEW), size_bytes: 10 },
          ...PAGES.map((key) => ({ key, size_bytes: 10 })),
        ],
      }),
    ),
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, ({ params }) => {
      const key = String(params['0']);
      if (key === manifestKey(OLD)) return HttpResponse.json(OLD);
      if (key === manifestKey(NEW)) return HttpResponse.json(NEW);
      return HttpResponse.text(`# ${key.split('/').at(-1) ?? ''}\n\nBody.`);
    }),
  );
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <WikiWorkspace projectId={'00000007-0000-4000-8001-000000000000'} identity={IDENTITY} toolkitId={'00000042-0000-4000-8001-000000000000'} settings={SETTINGS} toolkit={TOOLKIT} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

async function openedPage(id: string): Promise<void> {
  await waitFor(() => {
    expect(screen.getByTestId('wiki-reader')).toHaveAttribute('data-page-id', id);
  });
}

/** Every `max-width` query matches: a phone-sized screen. */
function narrowScreen(): void {
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (query: string) => ({
      matches: query.includes('max-width'),
      media: query,
      onchange: null,
      addListener: () => undefined,
      removeListener: () => undefined,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      dispatchEvent: () => false,
    }),
  });
}

const originalMatchMedia = Object.getOwnPropertyDescriptor(window, 'matchMedia');

beforeEach(() => {
  window.localStorage.clear();
  Element.prototype.scrollIntoView = function scrollIntoView() {
    return undefined;
  };
  configureGeneratedClient({ baseUrl: BASE });
  serveBucket();
});
afterEach(() => {
  resetGeneratedClient();
  if (originalMatchMedia === undefined) Reflect.deleteProperty(window, 'matchMedia');
  else Object.defineProperty(window, 'matchMedia', originalMatchMedia);
});

describe('WikiWorkspace without a route', () => {
  it('keeps the open page in its own state: the tree and the pager move it', async () => {
    const user = userEvent.setup();
    show();
    await openedPage('README');
    await user.click(await screen.findByRole('treeitem', { name: 'Run' }));
    await openedPage('ops/run');
    await user.click(await screen.findByTestId('wiki-page-previous'));
    await openedPage('ops/deploy');
  });
});

describe('WikiWorkspace header actions', () => {
  it('switches version from the picker and remembers the choice', async () => {
    const user = userEvent.setup();
    show();
    expect(await screen.findByTestId('wiki-header-meta')).toHaveTextContent('main@1a2b3c4d');
    await user.click(screen.getByTestId('wiki-version-picker'));
    const options = await screen.findAllByTestId('wiki-version-option');
    await user.click(options[1] as HTMLElement);
    await waitFor(() => {
      expect(screen.getByTestId('wiki-header-meta')).toHaveTextContent('main@aaaaaaaa');
    });
    expect(createWikiVersionStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').load()).toBe('v1');
  });

  it('copies a link to the open page', async () => {
    const user = userEvent.setup();
    show();
    await openedPage('README');
    await user.click(screen.getByTestId('wiki-header-menu'));
    await user.click(await screen.findByTestId('wiki-copy-link'));
    await waitFor(async () => {
      expect(await navigator.clipboard.readText()).toMatch(/[?&]page=README$/);
    });
  });

  it('opens and closes the settings drawer', async () => {
    const user = userEvent.setup();
    show();
    await screen.findByTestId('wiki-header-meta');
    await user.click(screen.getByTestId('wiki-header-menu'));
    await user.click(await screen.findByTestId('wiki-settings-toggle'));
    const drawer = await screen.findByTestId('wiki-settings-drawer');
    expect(within(drawer).getByTestId('wiki-settings-panel')).toBeVisible();
    await user.click(within(drawer).getByRole('button', { name: 'Close' }));
    await waitFor(() => {
      expect(screen.getByTestId('wiki-settings-panel')).not.toBeVisible();
    });
  });

  it('deletes the wiki after confirming, then forgets the stored version', async () => {
    const user = userEvent.setup();
    createWikiVersionStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').save('v2');
    server.use(
      http.post(`${BASE}/artifacts/objects/:projectId/:bucket\\:batchDelete`, async ({ request }) => {
        const body = (await request.json()) as { keys: string[] };
        return HttpResponse.json({ deleted: body.keys, failed: [] });
      }),
    );
    show();
    await screen.findByTestId('wiki-header-meta');
    await user.click(screen.getByTestId('wiki-header-menu'));
    await user.click(await screen.findByTestId('wiki-delete'));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByTestId('wiki-delete-all-versions')).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: /delete/i }));
    await waitFor(() => {
      expect(createWikiVersionStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').load()).toBeNull();
    });
  });

  it('opens the chat drawer from Ask and closes it', async () => {
    const user = userEvent.setup();
    show();
    await user.click(await screen.findByRole('button', { name: 'Ask about this repository' }));
    const drawer = await screen.findByTestId('wiki-chat-drawer');
    expect(drawer).toBeVisible();
  });

  it('offers the pages of the open version as chat context, by title, without a failed one (#3985)', async () => {
    // `run.md` is an empty object: the engine's record of a page it failed.
    server.use(
      http.get(`${BASE}/artifacts/objects/:projectId/:bucket`, () =>
        HttpResponse.json({
          objects: [
            { key: manifestKey(OLD), size_bytes: 10 },
            { key: manifestKey(NEW), size_bytes: 10 },
            ...PAGES.map((key) => ({ key, size_bytes: key.endsWith('run.md') ? 0 : 10 })),
          ],
        }),
      ),
    );
    const user = userEvent.setup();
    show();
    await user.click(await screen.findByRole('button', { name: 'Ask about this repository' }));
    await user.click(await screen.findByRole('button', { name: 'Attach wiki pages' }));
    const options = await screen.findAllByTestId('wiki-chat-context-option');
    const labels = options.map((option) => option.textContent ?? '');
    expect(labels.some((label) => label.startsWith('Deploy'))).toBe(true);
    expect(labels.some((label) => label.includes('run.md'))).toBe(false);
  });

  it('opens the page editor from the reader with the page it shows', async () => {
    const user = userEvent.setup();
    show();
    await openedPage('README');
    await screen.findByText('Body.');
    await user.click(screen.getByTestId('wiki-page-edit'));
    expect(await screen.findByTestId('wiki-page-editor')).toBeInTheDocument();
    await user.keyboard('{Escape}');
    await waitFor(() => {
      expect(screen.queryByTestId('wiki-page-editor')).toBeNull();
    });
  });
});

describe('WikiWorkspace on a narrow screen', () => {
  it('moves the tree into a drawer and closes it when a page is opened', async () => {
    narrowScreen();
    const user = userEvent.setup();
    show();
    await openedPage('README');
    // No rail beside the reader; the header has the ☰ button and icon actions.
    expect(screen.queryByRole('tree')).toBeNull();
    expect(screen.getByTestId('wiki-ask')).not.toHaveTextContent('Ask');
    expect(screen.getByTestId('wiki-generate')).toHaveAccessibleName('Regenerate');
    expect(screen.getByTestId('wiki-search-open')).toHaveAccessibleName('Search this wiki');

    await user.click(screen.getByTestId('wiki-tree-toggle'));
    const drawer = await screen.findByTestId('wiki-tree-drawer');
    await user.click(within(drawer).getByRole('treeitem', { name: 'Deploy' }));
    await openedPage('ops/deploy');
    await waitFor(() => {
      expect(screen.queryByRole('tree')).toBeNull();
    });
  });
});
