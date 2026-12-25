/**
 * The header's version controls (issue 3994 L2): the picker's "Compare
 * with…" opens the comparison, which closes again, and a pick still selects
 * a version.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { WikiManifest } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { WikiVersionControls } from './WikiVersionControls';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const NEW: WikiManifest = { wiki_id: 'w', wiki_version_id: 'v2', created_at: '2026-12-10T00:00:00Z', pages: ['wiki_pages/a.md'] };
const OLD: WikiManifest = { wiki_id: 'w', wiki_version_id: 'v1', created_at: '2026-12-01T00:00:00Z', pages: ['wiki_pages/a.md'] };
const VERSIONS = [
  { id: 'v2', wiki: NEW, label: 'Dec 10', latest: true },
  { id: 'v1', wiki: OLD, label: 'Dec 1', latest: false },
];

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, () => HttpResponse.text('# A\n')));
});
afterEach(() => {
  resetGeneratedClient();
});

describe('WikiVersionControls', () => {
  it('opens the comparison from the picker, and closes it', async () => {
    const user = userEvent.setup();
    const onSelectVersion = vi.fn();
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <WikiVersionControls projectId={'00000007-0000-4000-8001-000000000000'} versions={VERSIONS} selectedVersionId="v2" onSelectVersion={onSelectVersion} />
        </ThemeProvider>
      </QueryClientProvider>,
    );
    expect(screen.queryByTestId('wiki-compare-dialog')).toBeNull();
    await user.click(screen.getByTestId('wiki-version-picker'));
    await user.click(screen.getByTestId('wiki-version-compare'));
    expect(await screen.findByTestId('wiki-compare-summary')).toHaveTextContent('The two versions have the same pages, word for word.');
    await user.keyboard('{Escape}');
    await waitFor(() => {
      expect(screen.queryByTestId('wiki-compare-dialog')).toBeNull();
    });

    await user.click(screen.getByTestId('wiki-version-picker'));
    await user.click(screen.getAllByTestId('wiki-version-option')[1] as HTMLElement);
    expect(onSelectVersion).toHaveBeenCalledWith(OLD);
  });
});
