import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { WikiManifest } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { WikiPageView } from './WikiPageView';

const BASE = 'http://elitea.test/api/v2';
const OBJECT_ROUTE = `${BASE}/artifacts/objects/:projectId/:bucket/*`;
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const WIKI: WikiManifest = {
  wiki_id: 'acme--service--main',
  wiki_title: 'Service Wiki',
  pages: ['wiki_pages/architecture/router.md', 'wiki_pages/architecture/storage.md'],
};

function show(wiki: WikiManifest = WIKI, page: string = wiki.pages?.[0] ?? '') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <WikiPageView projectId="7" wiki={wiki} page={page} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('WikiPageView', () => {
  it('asks for the page by manifest key and renders it as markdown', async () => {
    let asked: string | null = null;
    server.use(
      http.get(OBJECT_ROUTE, ({ params }) => {
        asked = String(params['0']);
        return HttpResponse.text('# Router\n\nAssembled in **router.go**.');
      }),
    );

    show();
    // The key is the manifest's wiki_id joined to the path it lists, which is
    // how the provider writes them.
    await waitFor(() => {
      expect(asked).toBe('acme--service--main/wiki_pages/architecture/router.md');
    });
    const content = await screen.findByTestId('wiki-page-content');
    // MARKDOWN, not the literal asterisks.
    expect(content.querySelector('strong')?.textContent).toBe('router.go');
  });

  it('asks for an ABSOLUTE manifest entry as it is — the engine form — without doubling the wiki id', async () => {
    // The engine lists `{wiki_id}/wiki_pages/...`; the fixture runner lists
    // `wiki_pages/...`. Joining the id onto the first form asked the bucket
    // for a key nobody wrote, and the page read as "could not be loaded"
    // while the API read of the same key succeeded (DWIKI-014).
    let asked: string | null = null;
    server.use(
      http.get(OBJECT_ROUTE, ({ params }) => {
        asked = String(params['0']);
        return HttpResponse.text('# README');
      }),
    );
    show({ ...WIKI, pages: ['acme--service--main/wiki_pages/README.md'] });
    await waitFor(() => {
      expect(asked).toBe('acme--service--main/wiki_pages/README.md');
    });
    await screen.findByTestId('wiki-page-content');
  });

  it('reads the page it is given, not the first one', async () => {
    let asked: string | null = null;
    server.use(
      http.get(OBJECT_ROUTE, ({ params }) => {
        asked = String(params['0']);
        return HttpResponse.text('# Storage');
      }),
    );
    show(WIKI, 'wiki_pages/architecture/storage.md');
    await waitFor(() => {
      expect(asked).toBe('acme--service--main/wiki_pages/architecture/storage.md');
    });
    expect(await screen.findByTestId('wiki-page-content')).toHaveTextContent('Storage');
  });

  it('reports a page that could not be loaded', async () => {
    server.use(http.get(OBJECT_ROUTE, () => new HttpResponse(null, { status: 500 })));
    show();
    expect(await screen.findByTestId('wiki-page-error')).toBeVisible();
    expect(screen.queryByTestId('wiki-page-content')).toBeNull();
  });

  it('tells a non-text object from a page that says nothing', async () => {
    // Rendering nothing for an object this reader cannot show would look like a
    // page whose content is empty — two different facts.
    server.use(http.get(OBJECT_ROUTE, () => HttpResponse.json({ not: 'text' })));
    show();
    expect(await screen.findByTestId('wiki-page-unreadable')).toBeVisible();
    expect(screen.queryByTestId('wiki-page-content')).toBeNull();
  });
});
