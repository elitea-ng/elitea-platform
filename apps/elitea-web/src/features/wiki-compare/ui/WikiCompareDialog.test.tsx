/**
 * "Compare with…" (issue 3994 L2), over two versions served by MSW: the
 * summary counts what the newer one added, removed and changed, the list
 * names those pages, and choosing one shows its line diff.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { WikiManifest } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { WikiCompareDialog } from './WikiCompareDialog';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const WIKI = 'acme--svc--main';

function manifest(version: string, createdAt: string, pages: string[]): WikiManifest {
  return {
    wiki_id: WIKI,
    wiki_version_id: version,
    created_at: createdAt,
    schema_version: 3,
    pages: pages.map((page) => ({ key: `${WIKI}/versions/${version}/wiki_pages/${page}.md`, title: page.split('/').pop() ?? page })),
  };
}

const V1 = manifest('v1', '2026-12-01T10:00:00Z', ['arch/router', 'arch/same', 'arch/legacy']);
const V2 = manifest('v2', '2026-12-10T10:00:00Z', ['arch/router', 'arch/same', 'arch/storage']);
const VERSIONS = [
  { id: 'v2', wiki: V2, label: 'Dec 10', latest: true },
  { id: 'v1', wiki: V1, label: 'Dec 1', latest: false },
];
const BODIES: Record<string, string> = {
  'v1/wiki_pages/arch/router.md': '# Router\n\nThe router is in router.go.\n',
  'v2/wiki_pages/arch/router.md': '# Router\n\nThe router is assembled in router.go.\n',
  'v1/wiki_pages/arch/same.md': '# Same\n',
  'v2/wiki_pages/arch/same.md': '# Same\n',
  'v1/wiki_pages/arch/legacy.md': '# Legacy\n',
  'v2/wiki_pages/arch/storage.md': '# Storage\n\nObjects.\n',
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, ({ params }) => {
      const body = BODIES[String(params['0']).replace(`${WIKI}/versions/`, '')];
      return body === undefined ? new HttpResponse(null, { status: 404 }) : HttpResponse.text(body);
    }),
  );
});
afterEach(() => {
  resetGeneratedClient();
});

function show(openId = 'v2') {
  const onClose = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <WikiCompareDialog open onClose={onClose} projectId={'00000007-0000-4000-8001-000000000000'} versions={VERSIONS} openId={openId} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return { onClose };
}

describe('WikiCompareDialog', () => {
  it('compares the open version with the one before it and lists what differs', async () => {
    show();
    const dialog = await screen.findByTestId('wiki-compare-dialog');
    await waitFor(() => {
      expect(within(dialog).getByTestId('wiki-compare-summary')).toHaveTextContent(
        'Dec 1 → Dec 10: 1 added · 1 removed · 1 changed · 1 unchanged',
      );
    });
    const rows = within(dialog).getAllByTestId('wiki-compare-page');
    expect(rows.map((row) => [row.getAttribute('data-page-id'), row.getAttribute('data-status')])).toEqual([
      ['arch/router', 'changed'],
      ['arch/storage', 'added'],
      ['arch/legacy', 'removed'],
    ]);
  });

  it('shows a changed page as a line diff, and an added one as all new lines', async () => {
    const user = userEvent.setup();
    show();
    const dialog = await screen.findByTestId('wiki-compare-dialog');
    await waitFor(() => {
      expect(within(dialog).getAllByTestId('wiki-compare-page')).toHaveLength(3);
    });
    await user.click(within(dialog).getAllByTestId('wiki-compare-page')[0] as HTMLElement);
    const diff = await within(dialog).findByTestId('wiki-compare-diff');
    expect(diff.querySelector('[data-diff-kind="removed"]')).toHaveTextContent('The router is in router.go.');
    expect(diff.querySelector('[data-diff-kind="added"]')).toHaveTextContent('The router is assembled in router.go.');

    await user.click(within(dialog).getAllByTestId('wiki-compare-page')[1] as HTMLElement);
    await waitFor(() => {
      expect(within(dialog).getByTestId('wiki-compare-diff').querySelectorAll('[data-diff-kind="removed"]')).toHaveLength(0);
    });
    expect(within(dialog).getByTestId('wiki-compare-diff')).toHaveTextContent('Objects.');
  });

  it('reads older to newer when the older version is the one open', async () => {
    show('v1');
    const dialog = await screen.findByTestId('wiki-compare-dialog');
    await waitFor(() => {
      expect(within(dialog).getByTestId('wiki-compare-summary')).toHaveTextContent('Dec 1 → Dec 10');
    });
  });

  it('closes from its Close button', async () => {
    const user = userEvent.setup();
    const { onClose } = show();
    await screen.findByTestId('wiki-compare-dialog');
    // The header's close icon and the action bar's button share the name.
    const buttons = screen.getAllByRole('button', { name: 'Close' });
    await user.click(buttons[buttons.length - 1] as HTMLElement);
    expect(onClose).toHaveBeenCalled();
  });

  it('says a page could not be read instead of waiting for it', async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, ({ params }) =>
        String(params['0']).endsWith('v1/wiki_pages/arch/router.md')
          ? new HttpResponse(null, { status: 500 })
          : HttpResponse.text(BODIES[String(params['0']).replace(`${WIKI}/versions/`, '')] ?? ''),
      ),
    );
    show();
    const dialog = await screen.findByTestId('wiki-compare-dialog');
    const row = await within(dialog).findByText('Could not be read');
    await user.click(row);
    expect(await within(dialog).findByTestId('wiki-compare-unreadable')).toBeInTheDocument();
    expect(within(dialog).queryByTestId('wiki-compare-diff')).toBeNull();
  });

  it('compares with the version after the newest when no version is chosen', async () => {
    show('not-listed');
    const dialog = await screen.findByTestId('wiki-compare-dialog');
    await waitFor(() => {
      expect(within(dialog).getByTestId('wiki-compare-summary')).toHaveTextContent('Dec 1 → Dec 10');
    });
  });
});
