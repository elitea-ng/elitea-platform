/**
 * The search palette (issue 3988), over a wiki served by MSW: it reads the
 * open version's pages through the bucket, groups pages and content, jumps
 * to a heading, and hands an unanswered query to Ask.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, render, screen, waitFor, within } from '@testing-library/react';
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
  { id: 'ops/broken', key: 'wiki_pages/ops/broken.md', title: 'Broken', sectionTitle: 'Operations', failed: true },
];
const BODIES: Record<string, string> = {
  'arch/router.md': '# Router\n\nIntro.\n\n## Request handling\n\nEach request reaches a handler.\n',
  'ops/deploy.md': '# Deploy\n\n## Rollout\n\nShip it in one step.\n',
};

let reads: string[] = [];
function serveBodies(): void {
  server.use(
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, ({ params }) => {
      const key = String(params['0']);
      reads.push(key);
      const body = BODIES[key.replace(`${WIKI}/wiki_pages/`, '')];
      return body === undefined ? new HttpResponse(null, { status: 404 }) : HttpResponse.text(body);
    }),
  );
}

function show(over: Partial<WikiSearchPaletteProps> = {}) {
  const props: WikiSearchPaletteProps = {
    open: true,
    onClose: vi.fn(),
    source: { projectId: '00000007-0000-4000-8001-000000000000', wikiId: WIKI, versionKey: 'v1', pages: PAGES },
    scopeTitle: null,
    onOpenResult: vi.fn(),
    onAsk: vi.fn(),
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
  return { props, client };
}

beforeEach(() => {
  reads = [];
  configureGeneratedClient({ baseUrl: BASE });
  serveBodies();
});
afterEach(() => {
  resetGeneratedClient();
});

describe('WikiSearchPalette', () => {
  it('indexes the open version once, skipping failed pages, and focuses the field', async () => {
    show();
    await waitFor(() => {
      expect(reads.sort()).toEqual([`${WIKI}/wiki_pages/arch/router.md`, `${WIKI}/wiki_pages/ops/deploy.md`]);
    });
    await waitFor(() => {
      expect(screen.getByTestId('wiki-search-input')).toHaveFocus();
    });
  });

  it('jumps to a heading: the query, then Enter', async () => {
    const user = userEvent.setup();
    const { props } = show();
    await user.type(await screen.findByTestId('wiki-search-input'), 'handler');
    const content = await screen.findByTestId('wiki-search-content-result');
    expect(within(content).getByTestId('wiki-search-path')).toHaveTextContent('Router › Architecture › Request handling');
    expect(within(content).getByText('handler', { selector: 'mark' })).toBeInTheDocument();
    // No page is titled "handler": the content hit is the first row.
    await user.keyboard('{Enter}');
    expect(props.onOpenResult).toHaveBeenCalledWith({ pageId: 'arch/router', slug: 'request-handling', words: ['handler'] });
    expect(props.onClose).toHaveBeenCalled();
  });

  it('groups a title match under Pages and moves with the arrows', async () => {
    const user = userEvent.setup();
    const { props } = show();
    await user.type(await screen.findByTestId('wiki-search-input'), 'deploy');
    expect(await screen.findByTestId('wiki-search-page-result')).toHaveTextContent('Deploy');
    expect(screen.getByText('Pages')).toBeInTheDocument();
    await user.keyboard('{ArrowDown}{ArrowUp}{Enter}');
    expect(props.onOpenResult).toHaveBeenCalledWith({ pageId: 'ops/deploy', slug: null, words: [] });
  });

  it('always ends with Ask, the only row when nothing matches, and ⌘Enter asks', async () => {
    const user = userEvent.setup();
    const { props } = show({ scopeTitle: 'Router' });
    await user.type(await screen.findByTestId('wiki-search-input'), 'why is it slow');
    const ask = await screen.findByTestId('wiki-search-ask');
    expect(ask).toHaveTextContent('Ask about Router: why is it slow');
    expect(screen.queryByTestId('wiki-search-content-result')).toBeNull();
    await user.keyboard('{Control>}{Enter}{/Control}');
    expect(props.onAsk).toHaveBeenCalledWith('why is it slow');
  });

  it('offers no Ask where the wiki has no chat', async () => {
    const user = userEvent.setup();
    show({ onAsk: undefined });
    await user.type(await screen.findByTestId('wiki-search-input'), 'why is it slow');
    await waitFor(() => {
      expect(screen.queryByTestId('wiki-search-progress')).toBeNull();
    });
    expect(screen.queryByTestId('wiki-search-ask')).toBeNull();
  });

  it('rebuilds the index when a page it holds comes back with new text (an edit saved)', async () => {
    const user = userEvent.setup();
    const { client } = show();
    const input = await screen.findByTestId('wiki-search-input');
    await user.type(input, 'handler');
    await screen.findByTestId('wiki-search-content-result');
    act(() => {
      client.setQueryData(['deepwiki', 'page', '00000007-0000-4000-8001-000000000000', WIKI, 'wiki_pages/arch/router.md'], {
        text: '# Router\n\n## Request handling\n\nEach request reaches a dispatcher.\n',
      });
    });
    await user.clear(input);
    await user.type(input, 'dispatcher');
    expect(await screen.findByTestId('wiki-search-content-result')).toHaveTextContent('dispatcher');
  });

  it('keeps the highlighted row in view as the arrows move it', async () => {
    const user = userEvent.setup();
    const scrolled: Element[] = [];
    const original = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollIntoView');
    Element.prototype.scrollIntoView = function scrollIntoView(this: Element) {
      scrolled.push(this);
    };
    try {
      show();
      await user.type(await screen.findByTestId('wiki-search-input'), 'deploy');
      const first = await screen.findByTestId('wiki-search-page-result');
      await user.keyboard('{ArrowDown}');
      const highlighted = document.querySelector('[data-active="true"]');
      expect(highlighted).not.toBe(first);
      expect(scrolled.at(-1)).toBe(highlighted);
    } finally {
      if (original === undefined) Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
      else Object.defineProperty(Element.prototype, 'scrollIntoView', original);
    }
  });

  it('opens a clicked result', async () => {
    const user = userEvent.setup();
    const { props } = show();
    await user.type(await screen.findByTestId('wiki-search-input'), 'rollout');
    await user.click(await screen.findByTestId('wiki-search-content-result'));
    expect(props.onOpenResult).toHaveBeenCalledWith({ pageId: 'ops/deploy', slug: 'rollout', words: ['rollout'] });
  });
});
