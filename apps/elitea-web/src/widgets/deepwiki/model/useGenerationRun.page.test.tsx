/**
 * One page written again (issue 3994 L7) through the workspace's one
 * generation run: `generate_page` with the page key and the version, polled
 * on its own tool, shown in the card, resumed after a reload.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { WikiGenerationCard } from '../ui/WikiGenerationCard';
import { createPageRegenerationStorage } from '../lib/generationStorage';
import { useGenerationRun } from './useGenerationRun';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const PAGE = 'acme--svc--main/versions/V2/wiki_pages/core/store.md';

function Harness() {
  const run = useGenerationRun({ projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', settings: { code_toolkit: '00000009-0000-4000-8001-000000000000' }, hasWiki: true });
  return (
    <>
      <button type="button" onClick={() => void run.regeneratePage(PAGE, 'V2')}>
        regenerate
      </button>
      <WikiGenerationCard run={run} />
    </>
  );
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <Harness />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  window.localStorage.clear();
  configureGeneratedClient({ baseUrl: BASE });
  server.use(http.get(`${BASE}/deepwiki/slots/:projectId`, () => HttpResponse.json({ total: 5, active: 0, can_start: true })));
});
afterEach(() => {
  resetGeneratedClient();
});

describe('regenerating one page', () => {
  it('invokes generate_page with the page and the version, and polls it on its own tool', async () => {
    let invoked: { tool: string; body: unknown } | null = null;
    const polledTools: string[] = [];
    server.use(
      http.post(`${BASE}/deepwiki/tools/:p/:tk/:tool/invoke`, async ({ request, params }) => {
        invoked = { tool: String(params['tool']), body: await request.json() };
        return HttpResponse.json({ invocation_id: 'page-1' });
      }),
      http.get(`${BASE}/deepwiki/invocations/:p/:tk/:tool/:id`, ({ params }) => {
        polledTools.push(String(params['tool']));
        return HttpResponse.json({ status: 'Completed', result: '[]' });
      }),
    );
    show();
    fireEvent.click(screen.getByText('regenerate'));
    expect(await screen.findByText('Page regenerated')).toBeInTheDocument();
    expect(invoked).toEqual({
      tool: 'generate_page',
      body: { configuration: { parameters: { code_toolkit: '00000009-0000-4000-8001-000000000000' } }, parameters: { page_key: PAGE, wiki_version_id: 'V2' } },
    });
    expect(new Set(polledTools)).toEqual(new Set(['generate_page']));
    // Settled: a reload has nothing to resume. The storage is cleared by the
    // run's onSettled, a PASSIVE effect React runs on a macrotask after the
    // commit that shows "Page regenerated" (useWikiGeneration), so it is
    // waited for, not read in the same tick the headline was found.
    await waitFor(() => {
      expect(createPageRegenerationStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').load()).toBeNull();
    });
  });

  it('resumes a page regeneration after a reload', async () => {
    createPageRegenerationStorage('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000').save({ invocationId: 'page-2', startedAt: Date.now() });
    const polled: string[] = [];
    server.use(
      http.get(`${BASE}/deepwiki/invocations/:p/:tk/:tool/:id`, ({ params }) => {
        polled.push(`${String(params['tool'])}/${String(params['id'])}`);
        return HttpResponse.json({ status: 'InProgress' });
      }),
    );
    show();
    await waitFor(() => {
      expect(polled).toContain('generate_page/page-2');
    });
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Regenerating page');
  });
});
