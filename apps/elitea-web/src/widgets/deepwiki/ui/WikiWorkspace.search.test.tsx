/**
 * The workspace's search and generation surfaces (issues 3988, 3989): ⌘K and
 * the header's Search open the palette; a result opens its page at the
 * heading, which flashes; the Ask row prefills the wiki chat; a running
 * generation sits at the foot of the tree; no wiki is a hero; a refused
 * listing is the restricted state.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { RepositoryIdentity, ToolkitSettings, WikiManifest } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { createGenerationStorage } from '../lib/generationStorage';
import { FLASH_ATTRIBUTE } from '../lib/useHeadingAnchors';
import { WikiWorkspace } from './WikiWorkspace';

const BASE = 'http://elitea.test/api/v2';
const LIST = `${BASE}/artifacts/objects/:projectId/:bucket`;
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const WIKI_ID = 'acme--svc--main';
const IDENTITY: RepositoryIdentity = { repository: 'acme/svc', branch: null };
const SETTINGS: ToolkitSettings = { repository: 'acme/svc', branch: 'main', code_toolkit: '00000009-0000-4000-8001-000000000000' };
const TOOLKIT = { id: '00000042-0000-4000-8001-000000000000', name: 'Svc wiki', type: 'wikis', settings: SETTINGS };
const PAGES = [`${WIKI_ID}/wiki_pages/README.md`, `${WIKI_ID}/wiki_pages/ops/deploy.md`];
const MANIFEST: WikiManifest = {
  wiki_id: WIKI_ID,
  wiki_title: 'Service Wiki',
  wiki_version_id: 'v1',
  repository: 'acme/svc',
  branch: 'main',
  pages: PAGES,
};
const MANIFEST_KEY = `${WIKI_ID}/wiki_manifest_v1.json`;
const BODIES: Record<string, string> = {
  [PAGES[0] ?? '']: '# Service\n\nAn overview.\n',
  [PAGES[1] ?? '']: '# Deploy\n\nHow to ship.\n\n## Rollback\n\nRevert the canary first.\n',
};

function serveWiki(): void {
  server.use(
    http.get(LIST, () =>
      HttpResponse.json({ objects: [{ key: MANIFEST_KEY, size_bytes: 10 }, ...PAGES.map((key) => ({ key, size_bytes: 10 }))] }),
    ),
    http.get(`${LIST}/*`, ({ params }) => {
      const key = String(params['0']);
      if (key === MANIFEST_KEY) return HttpResponse.json(MANIFEST);
      return HttpResponse.text(BODIES[key] ?? '');
    }),
    http.get(`${BASE}/deepwiki/slots/:projectId`, () => HttpResponse.json({ total: 5, active: 1, can_start: true })),
  );
}

function show(withToolkit = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const toolkitProps = withToolkit ? { toolkitId: '00000042-0000-4000-8001-000000000000', settings: SETTINGS, toolkit: TOOLKIT } : {};
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <WikiWorkspace projectId={'00000007-0000-4000-8001-000000000000'} identity={IDENTITY} {...toolkitProps} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  window.localStorage.clear();
  Element.prototype.scrollIntoView = function scrollIntoView() {
    return undefined;
  };
  configureGeneratedClient({ baseUrl: BASE });
  serveWiki();
});
afterEach(() => {
  resetGeneratedClient();
});

describe('search in the workspace', () => {
  it('⌘K opens the palette; a content hit opens its page at the heading, which flashes', async () => {
    const user = userEvent.setup();
    show();
    await screen.findByTestId('wiki-header-meta');
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    await user.type(await screen.findByTestId('wiki-search-input'), 'canary');
    await user.click(await screen.findByTestId('wiki-search-content-result'));
    await waitFor(() => {
      expect(screen.getByTestId('wiki-reader')).toHaveAttribute('data-page-id', 'ops/deploy');
    });
    const heading = await screen.findByRole('heading', { name: /Rollback/ });
    await waitFor(() => {
      expect(heading).toHaveAttribute(FLASH_ATTRIBUTE, 'true');
    });
    expect(screen.queryByTestId('wiki-search-palette')).toBeNull();
  });

  it('opens from the header Search, and hands an unanswered query to the chat, prefilled', async () => {
    const user = userEvent.setup();
    show();
    await user.click(await screen.findByTestId('wiki-search-open'));
    await user.type(await screen.findByTestId('wiki-search-input'), 'who owns billing');
    await user.click(await screen.findByTestId('wiki-search-ask'));
    await screen.findByTestId('wiki-chat-drawer');
    await waitFor(() => {
      expect(screen.getByLabelText('Question')).toHaveValue('who owns billing');
    });
  });

  it('scopes Ask to the page after a click on its text, which focuses nothing', async () => {
    const user = userEvent.setup();
    show();
    const text = await screen.findByText('An overview.');
    await user.click(text);
    expect(document.activeElement).toBe(document.body);
    fireEvent.keyDown(document.body, { key: 'k', metaKey: true });
    await user.type(await screen.findByTestId('wiki-search-input'), 'zzz');
    expect(await screen.findByTestId('wiki-search-ask')).toHaveTextContent('Ask about Overview: zzz');
  });

  it('is about the whole wiki after a click outside the page', async () => {
    const user = userEvent.setup();
    show();
    await screen.findByText('An overview.');
    await user.click(screen.getByTestId('wiki-header-meta'));
    fireEvent.keyDown(document.body, { key: 'k', metaKey: true });
    await user.type(await screen.findByTestId('wiki-search-input'), 'zzz');
    expect(await screen.findByTestId('wiki-search-ask')).toHaveTextContent('Ask: zzz');
  });

  it('offers no Ask in the palette where the wiki has no chat', async () => {
    const user = userEvent.setup();
    show(false);
    await screen.findByTestId('wiki-header-meta');
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    await user.type(await screen.findByTestId('wiki-search-input'), 'canary');
    await screen.findByTestId('wiki-search-content-result');
    expect(screen.queryByTestId('wiki-search-ask')).toBeNull();
  });

  it('scopes Ask to the page when the palette opens from inside it', async () => {
    const user = userEvent.setup();
    show();
    const reader = await screen.findByTestId('wiki-reader');
    await screen.findByText('An overview.');
    fireEvent.keyDown(reader, { key: 'k', ctrlKey: true });
    await user.type(await screen.findByTestId('wiki-search-input'), 'zzz');
    expect(await screen.findByTestId('wiki-search-ask')).toHaveTextContent('Ask about Overview: zzz');
    await user.keyboard('{Enter}');
    // The question is scoped to the page (issue 3990): the scope chip, not a
    // hand-picked attachment, carries it to the request as `context_paths`.
    const scope = await screen.findByTestId('wiki-chat-scope');
    expect(scope).toHaveAttribute('data-scope', 'page');
    expect(scope).toHaveTextContent('This page');
    expect(screen.queryByTestId('wiki-chat-context-chips')).toBeNull();
    expect(screen.getByLabelText('Question')).toHaveValue('zzz');
  });
});

describe('search over a version-3 wiki (issue 3985)', () => {
  const V3 = `${WIKI_ID}/versions/v3/wiki_pages`;
  const V3_MANIFEST: WikiManifest = {
    schema_version: 3,
    wiki_id: WIKI_ID,
    wiki_title: 'Service Wiki',
    wiki_version_id: 'v3',
    repository: 'acme/svc',
    branch: 'main',
    sections: [{ section: 'ops', title: 'Operations', order: 1 }],
    pages: [
      { key: `${V3}/README.md`, kind: 'index', title: 'Overview', status: 'ok' },
      { key: `${V3}/ops/deploy.md`, title: 'Shipping it', section: 'ops', section_title: 'Operations', order: 1, status: 'ok' },
      { key: `${V3}/ops/broken.md`, title: 'Broken page', section: 'ops', section_title: 'Operations', order: 2, status: 'failed', error: 'timeout' },
    ],
  };
  const V3_BODIES: Record<string, string> = {
    [`${V3}/README.md`]: '# Service\n\nAn overview.\n',
    [`${V3}/ops/deploy.md`]: '# Shipping it\n\n## Rollback\n\nRevert the canary first.\n',
  };

  it("reads the version's own page keys, skips a failed page, and titles results from the manifest", async () => {
    const reads: string[] = [];
    const manifestKey = `${WIKI_ID}/wiki_manifest_v3.json`;
    server.use(
      http.get(LIST, () =>
        HttpResponse.json({
          objects: [manifestKey, `${V3}/README.md`, `${V3}/ops/deploy.md`].map((key) => ({ key, size_bytes: 10 })),
        }),
      ),
      http.get(`${LIST}/*`, ({ params }) => {
        const key = String(params['0']);
        if (key === manifestKey) return HttpResponse.json(V3_MANIFEST);
        reads.push(key);
        return HttpResponse.text(V3_BODIES[key] ?? '');
      }),
    );
    const user = userEvent.setup();
    show();
    await screen.findByTestId('wiki-header-meta');
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
    const input = await screen.findByTestId('wiki-search-input');
    await user.type(input, 'canary');
    const hit = await screen.findByTestId('wiki-search-content-result');
    expect(within(hit).getByTestId('wiki-search-path')).toHaveTextContent('Shipping it › Operations › Rollback');
    expect(reads).not.toContain(`${V3}/ops/broken.md`);
    expect(reads.every((key) => key.startsWith(`${V3}/`))).toBe(true);
    await user.clear(input);
    await user.type(input, 'shipping');
    expect(await screen.findByTestId('wiki-search-page-result')).toHaveTextContent('Shipping it');
  });
});

describe('generation in the workspace', () => {
  it('puts a running generation at the foot of the tree', async () => {
    createGenerationStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').save({ invocationId: 'inv-1', startedAt: Date.now() });
    server.use(
      http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
        HttpResponse.json({ status: 'InProgress', custom_events: [{ data: { message: 'Writing pages' } }] }),
      ),
    );
    show();
    const footer = await screen.findByTestId('wiki-rail-footer');
    await waitFor(() => {
      expect(within(footer).getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'running');
    });
    expect(screen.getByTestId('wiki-generate-stop')).toBeInTheDocument();
  });

  it('with no wiki, a STOPPED first run gives Generate back, and says it was stopped, not failed', async () => {
    server.use(http.get(LIST, () => HttpResponse.json({ objects: [] })));
    createGenerationStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').save({ invocationId: 'inv-1', startedAt: Date.now() });
    let cancelled = false;
    server.use(
      http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
        HttpResponse.json(
          cancelled
            ? { status: 'Error', error: 'Generate_wiki failed: Invocation cancelled' }
            : { status: 'InProgress', custom_events: [{ data: { message: 'Cloning' } }] },
        ),
      ),
      http.delete(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () => {
        cancelled = true;
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    show();
    const hero = await screen.findByTestId('wiki-hero');
    await waitFor(() => {
      expect(hero).toHaveAttribute('data-state', 'generating');
    });
    expect(screen.queryByTestId('wiki-generate')).toBeNull();
    await user.click(await screen.findByTestId('wiki-generation-stop'));

    await waitFor(
      () => {
        expect(screen.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'stopped');
      },
      { timeout: 10_000 },
    );
    expect(screen.getByTestId('wiki-hero')).toHaveAttribute('data-state', 'empty');
    expect(screen.getByTestId('wiki-generate')).toBeVisible();
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Generation stopped');
    expect(screen.queryByTestId('wiki-generation-error')).toBeNull();
    expect(screen.queryByTestId('wiki-generation-retry')).toBeNull();
  });

  it('with no wiki, the hero names the source it will generate from', async () => {
    server.use(http.get(LIST, () => HttpResponse.json({ objects: [] })));
    show();
    const hero = await screen.findByTestId('wiki-hero');
    expect(within(hero).getByTestId('wiki-hero-source')).toHaveTextContent('From acme/svc on main');
    await waitFor(() => {
      expect(within(hero).getByTestId('wiki-generate')).toBeEnabled();
    });
    expect(screen.getAllByTestId('wiki-generate')).toHaveLength(1);
  });
});

describe('a wiki the caller may not read', () => {
  it('shows the restricted state, and nothing of the wiki, on a refused listing', async () => {
    server.use(http.get(LIST, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })));
    show();
    expect(await screen.findByTestId('wiki-restricted')).toHaveTextContent("You can't read this wiki's source");
    expect(screen.queryByText('The wikis for this project could not be loaded.')).toBeNull();
    expect(screen.queryByRole('tree')).toBeNull();
  });
});
