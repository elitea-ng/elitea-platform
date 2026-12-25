/**
 * The DeepWiki page's HEADER and the panels it opens (issue 77; the header
 * became a PageHeader with a ⋮ menu in issue 3984).
 *
 * `DeepWiki.test.tsx` beside this one renders the page WITHOUT `settings` and
 * WITHOUT `toolkit`, because it is about which wiki version is remembered. That
 * leaves `hasToolkit` false on every render it makes, so the settings toggle,
 * the Generate split button, the "Ask about this repository" button, the page editor
 * and the delete-and-forget callback were reached by NOTHING: eight of
 * `DeepWiki.tsx`'s sixteen functions measured zero.
 *
 * A page rendered only in its degraded shape is the same class of blind spot as
 * a composition root nobody mounts — the file reads as covered and the branch
 * an operator actually sees does not run. These tests render it in the shape a
 * real toolkit produces.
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
import { createWikiVersionStorage } from '@/widgets/deepwiki';
import { server } from '@/test/setup';

import { DeepWiki } from './DeepWiki';

const BASE = 'http://elitea.test/api/v2';
const LIST_ROUTE = `${BASE}/artifacts/objects/:projectId/:bucket`;
const OBJECT_ROUTE = `${BASE}/artifacts/objects/:projectId/:bucket/*`;
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const PROJECT_ID = '00000007-0000-4000-8001-000000000000';
const TOOLKIT_ID = '00000042-0000-4000-8001-000000000000';
const IDENTITY: RepositoryIdentity = { repository: 'acme/notes-service', branch: null };
const SETTINGS: ToolkitSettings = { repository: 'acme/notes-service', branch: 'main' };
const TOOLKIT = { id: '00000042-0000-4000-8001-000000000000', name: 'Notes wiki', type: 'wikis', settings: SETTINGS };

const MAIN: WikiManifest = {
  wiki_id: 'acme--notes-service--main',
  wiki_title: 'notes-service (main)',
  repository: 'acme/notes-service',
  branch: 'main',
  pages: ['wiki_pages/overview/main-page.md'],
};
const MANIFEST_KEY = `${MAIN.wiki_id ?? ''}/wiki_manifest_1.json`;

function serveBucket(): void {
  server.use(
    http.get(LIST_ROUTE, () =>
      HttpResponse.json({ objects: [{ key: MANIFEST_KEY, size_bytes: 1 }] }),
    ),
    http.get(OBJECT_ROUTE, ({ params }) =>
      String(params['0']) === MANIFEST_KEY
        ? HttpResponse.json(MAIN)
        : HttpResponse.text('# The overview page'),
    ),
  );
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <DeepWiki
          projectId={PROJECT_ID}
          identity={IDENTITY}
          toolkitId={TOOLKIT_ID}
          settings={SETTINGS}
          toolkit={TOOLKIT}
        />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

/** Opens the header's ⋮ menu and picks an item. */
async function pickFromMenu(user: ReturnType<typeof userEvent.setup>, testId: string): Promise<void> {
  await user.click(await screen.findByTestId('wiki-header-menu'));
  await user.click(await screen.findByTestId(testId));
}

beforeEach(() => {
  window.localStorage.clear();
  configureGeneratedClient({ baseUrl: BASE });
  serveBucket();
});
afterEach(() => {
  resetGeneratedClient();
});

describe('DeepWiki header controls', () => {
  it('shows the toolkit-owned controls only when a toolkit is known', async () => {
    const user = userEvent.setup();
    show();

    // Both are gated on `hasToolkit`, which needs BOTH a toolkit id and its
    // settings. The version-selection suite passes only the id, so neither of
    // these had ever rendered.
    expect(await screen.findByRole('button', { name: 'Ask about this repository' })).toBeInTheDocument();
    expect(await screen.findByTestId('wiki-search-open')).toBeInTheDocument();
    expect(await screen.findByTestId('wiki-generate-options')).toBeInTheDocument();
    await user.click(screen.getByTestId('wiki-header-menu'));
    expect(await screen.findByTestId('wiki-settings-toggle')).toHaveTextContent('Settings');
  });

  it('shows the real meta line and no slots chip in the header', async () => {
    show();
    const meta = await screen.findByTestId('wiki-header-meta');
    expect(meta).toHaveTextContent('acme/notes-service · main · 1 page');
    expect(screen.getByTestId('wiki-header')).not.toHaveTextContent(/slots/i);
  });

  it('opens the settings in a drawer from the menu, and closes it', async () => {
    const user = userEvent.setup();
    show();
    await screen.findByTestId('wiki-header-meta');

    await pickFromMenu(user, 'wiki-settings-toggle');
    const drawer = await screen.findByTestId('wiki-settings-drawer');
    // In a drawer, not inline: the panel is inside the side panel, beside the
    // wiki, and nothing above the reader grew.
    expect(drawer).toContainElement(screen.getByTestId('wiki-settings-panel'));
    expect(screen.getByTestId('wiki-reader-column')).not.toContainElement(screen.getByTestId('wiki-settings-panel'));

    await user.click(within(drawer).getByRole('button', { name: 'Close' }));
    await waitFor(() => {
      expect(screen.getByTestId('wiki-settings-panel')).not.toBeVisible();
    });
  });

  it('opens the chat drawer for the open wiki', async () => {
    const user = userEvent.setup();
    show();

    await user.click(await screen.findByRole('button', { name: 'Ask about this repository' }));

    // The drawer is rendered by the page only when `chatTargetFor` produced a
    // target, which needs the toolkit id AND the settings — the same pair the
    // header button is gated on, resolved separately.
    expect(await screen.findByTestId('wiki-chat-drawer')).toBeInTheDocument();
  });

  it('forgets the stored version when the open wiki is deleted', async () => {
    const storage = createWikiVersionStorage(PROJECT_ID, TOOLKIT_ID);
    storage.save(MAIN.wiki_id ?? '');
    server.use(
      http.post(`${BASE}/artifacts/objects/:projectId/:bucket/batch-delete`, () =>
        HttpResponse.json({ deleted: [MANIFEST_KEY], errors: [] }),
      ),
    );
    const user = userEvent.setup();
    show();

    await screen.findByTestId('wiki-header-meta');
    await pickFromMenu(user, 'wiki-delete');
    // The confirmation the delete item asks for.
    const confirm = await screen.findByRole('button', { name: /^delete$/i });
    await user.click(confirm);

    // THE POINT: the stored choice is CLEARED, not merely dropped from state.
    // A deleted wiki left in storage is looked up on every later visit and
    // re-selected the moment a wiki with the same id is generated again.
    await waitFor(() => {
      expect(storage.load()).toBeNull();
    });
  });

  it('keeps the settings panel and its saved notice while the listing reloads for new settings', async () => {
    // A save that changes the repository changes the listing's identity, so
    // the listing is pending again. The page used to return only "Loading
    // wikis…" then, which unmounted the settings panel; it came back without
    // the "Settings saved" notice (the native real-engine journey's failure).
    const user = userEvent.setup();
    server.use(
      http.put(`${BASE}/elitea_core/tool/prompt_lib/:projectId/:toolkitId`, async ({ request }) =>
        HttpResponse.json({ ...((await request.json()) as Record<string, unknown>), id: '00000042-0000-4000-8001-000000000000' }),
      ),
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
    const page = (identity: RepositoryIdentity, settings: ToolkitSettings) => (
      <QueryClientProvider client={client}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <DeepWiki
            projectId={PROJECT_ID}
            identity={identity}
            toolkitId={TOOLKIT_ID}
            settings={settings}
            toolkit={{ ...TOOLKIT, settings }}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(page(IDENTITY, SETTINGS));

    await screen.findByTestId('wiki-header-meta');
    await pickFromMenu(user, 'wiki-settings-toggle');
    await user.click(await screen.findByTestId('wiki-settings-save'));
    await screen.findByTestId('wiki-settings-saved');

    // The saved settings name another repository; its listing never answers
    // within this test, so it stays pending.
    server.use(http.get(LIST_ROUTE, () => new Promise<never>(() => undefined)));
    const moved: ToolkitSettings = { repository: 'acme/other-service', branch: 'main' };
    rerender(page({ repository: 'acme/other-service', branch: null }, moved));

    // The new listing is still pending; the panel and its notice are not
    // replaced by a page-wide loading state.
    await waitFor(() => {
      expect(screen.queryByTestId('wiki-header-meta')).toBeNull();
    });
    expect(screen.getByTestId('wiki-settings-panel')).toBeInTheDocument();
    expect(screen.getByTestId('wiki-settings-saved')).toBeVisible();
    // Whether a wiki exists is unknown until the list loads, so no Generate
    // is offered: "no wiki" would skip the regenerate confirmation.
    expect(screen.queryByTestId('wiki-generate')).toBeNull();
  });
});
