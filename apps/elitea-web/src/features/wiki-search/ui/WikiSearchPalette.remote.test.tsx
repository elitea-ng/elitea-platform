/**
 * The palette's server hits (issue 3994 L3/L4), over a facade served by MSW:
 * once typing pauses, the wiki's section index and its symbol search are
 * asked; their rows join under their own labels after the local ones, a
 * section opens its page at its heading, and a symbol is handed to the
 * workspace.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import type { SearchPage } from '../lib/pageSections';
import { WikiSearchPalette, type WikiSearchPaletteProps } from './WikiSearchPalette';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const WIKI = 'acme--svc--main';
const PAGES: SearchPage[] = [
  { id: 'arch/router', key: 'wiki_pages/arch/router.md', title: 'Router', sectionTitle: 'Architecture', failed: false },
  { id: 'ops/deploy', key: 'wiki_pages/ops/deploy.md', title: 'Deploy', sectionTitle: 'Operations', failed: false },
];
const ANSWERS: Record<string, string> = {
  search_wiki: '1. <wiki_page: wiki_pages/ops/deploy.md#rollout> — Deploy › Rollout (score 0.7000)\n   Ship it in one step.',
  search_symbols: '1. `Router` (class) <code_source: internal/api/router.go:L12-L40> [2 refs] — Wires every route.',
};

let invokes: string[] = [];
beforeEach(() => {
  invokes = [];
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, () => HttpResponse.text('# Page\n\nNothing about the query.\n')),
    http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, ({ params }) => {
      const tool = String(params['tool']);
      invokes.push(`${String(params['toolkit'])}/${tool}`);
      return HttpResponse.json({ invocation_id: tool }, { status: 202 });
    }),
    http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:id`, ({ params }) =>
      HttpResponse.json({ status: 'Completed', result: JSON.stringify([{ object_type: 'message', data: ANSWERS[String(params['tool'])] }]) }),
    ),
  );
});
afterEach(() => {
  resetGeneratedClient();
});

function show(over: Partial<WikiSearchPaletteProps> = {}) {
  const props: WikiSearchPaletteProps = {
    open: true,
    onClose: vi.fn(),
    source: { projectId: '00000007-0000-4000-8001-000000000000', wikiId: WIKI, versionKey: 'v1', pages: PAGES },
    scopeTitle: null,
    onOpenResult: vi.fn(),
    onAsk: vi.fn(),
    remote: { target: { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', llmModel: 'm', embeddingModel: undefined }, versionKey: 'v1', symbols: true },
    onOpenSymbol: vi.fn(),
    ...over,
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <WikiSearchPalette {...props} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return props;
}

describe('WikiSearchPalette server hits', () => {
  it('labels the server section and the symbol, after the local rows, with the latency', async () => {
    const user = userEvent.setup();
    show();
    await user.type(await screen.findByTestId('wiki-search-input'), 'rollout');
    const section = await screen.findByTestId('wiki-search-server-result', {}, { timeout: 3000 });
    expect(within(section).getByTestId('wiki-search-path')).toHaveTextContent('Deploy › Rollout');
    expect(within(section).getByTestId('wiki-search-server-tag')).toHaveTextContent('Search index');
    expect(screen.getByTestId('wiki-search-group-server')).toHaveTextContent('From the search index');
    const symbol = screen.getByTestId('wiki-search-symbol-result');
    expect(symbol).toHaveTextContent('Router · class');
    expect(within(symbol).getByTestId('wiki-search-symbol-path')).toHaveTextContent('internal/api/router.go · L12–40');
    expect(screen.getByTestId('wiki-search-group-symbol')).toHaveTextContent('Symbols');
    expect(screen.getByTestId('wiki-search-group-server').getAttribute('data-latency-ms')).toMatch(/^\d+$/);
    expect(invokes.sort()).toEqual(['wikis_query/search_symbols', 'wikis_query/search_wiki']);
    // Ask stays the last row.
    const rows = within(screen.getByTestId('wiki-search-results')).getAllByRole('button');
    expect(rows.at(-1)).toHaveAttribute('data-testid', 'wiki-search-ask');
  });

  it('opens a server section at its heading, with the searched words to highlight', async () => {
    const user = userEvent.setup();
    const props = show();
    await user.type(await screen.findByTestId('wiki-search-input'), 'rollout');
    await user.click(await screen.findByTestId('wiki-search-server-result', {}, { timeout: 3000 }));
    expect(props.onOpenResult).toHaveBeenCalledWith({ pageId: 'ops/deploy', slug: 'rollout', words: ['rollout'] });
    expect(props.onClose).toHaveBeenCalled();
  });

  it('hands a chosen symbol to the workspace', async () => {
    const user = userEvent.setup();
    const props = show();
    await user.type(await screen.findByTestId('wiki-search-input'), 'router');
    await user.click(await screen.findByTestId('wiki-search-symbol-result', {}, { timeout: 3000 }));
    expect(props.onOpenSymbol).toHaveBeenCalledWith(expect.objectContaining({ name: 'Router', startLine: 12, endLine: 40 }));
    expect(props.onOpenResult).not.toHaveBeenCalled();
  });

  it('asks the server nothing for a one-letter query, or without a toolkit', async () => {
    const user = userEvent.setup();
    show({ remote: undefined });
    await user.type(await screen.findByTestId('wiki-search-input'), 'rollout');
    await screen.findByTestId('wiki-search-ask');
    await new Promise((resolve) => setTimeout(resolve, 500));
    expect(invokes).toEqual([]);
  });

  it('keeps the row the user moved to highlighted when the server rows arrive before it', async () => {
    const user = userEvent.setup();
    const props = show();
    await user.type(await screen.findByTestId('wiki-search-input'), 'rollout');
    // Up from the first row wraps to the last: Ask, before the server answers.
    await user.keyboard('{ArrowUp}');
    expect(screen.getByTestId('wiki-search-ask')).toHaveAttribute('data-active', 'true');
    await screen.findByTestId('wiki-search-server-result', {}, { timeout: 3000 });
    expect(screen.getByTestId('wiki-search-ask')).toHaveAttribute('data-active', 'true');
    await user.keyboard('{Enter}');
    expect(props.onAsk).toHaveBeenCalledWith('rollout');
    expect(props.onOpenResult).not.toHaveBeenCalled();
  });

  it('keeps the last server rows while the next query settles', async () => {
    const user = userEvent.setup();
    show();
    const input = await screen.findByTestId('wiki-search-input');
    await user.type(input, 'rollout');
    await screen.findByTestId('wiki-search-symbol-result', {}, { timeout: 3000 });
    await user.type(input, 's');
    expect(screen.getByTestId('wiki-search-symbol-result')).toBeInTheDocument();
  });

  it('asks no symbol search where symbols cannot be opened', async () => {
    const user = userEvent.setup();
    show({ remote: { target: { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', llmModel: 'm', embeddingModel: undefined }, versionKey: 'v1', symbols: false } });
    await user.type(await screen.findByTestId('wiki-search-input'), 'rollout');
    await screen.findByTestId('wiki-search-server-result', {}, { timeout: 3000 });
    expect(invokes).toEqual(['wikis_query/search_wiki']);
    expect(screen.queryByTestId('wiki-search-symbol-result')).toBeNull();
  });
});
