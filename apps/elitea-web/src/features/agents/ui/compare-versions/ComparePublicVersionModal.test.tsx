import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import type { AgentPipelineVersionOption } from '../../lib/types';
import { ComparePublicVersionModal } from './ComparePublicVersionModal';

const BASE = '/api/v2';
const PROJECT = '00000007-0000-4000-8001-000000000000';
const APP = '00000042-0000-4000-8001-000000000000';
const LISTING = '00000100-0000-4000-8001-000000000000';
const PUB1 = '00000201-0000-4000-8001-000000000000';
const PUB2 = '00000202-0000-4000-8001-000000000000';
const PUB_YANKED = '00000203-0000-4000-8001-000000000000';
const MINE1 = '00000301-0000-4000-8001-000000000000';
const MINE2 = '00000302-0000-4000-8001-000000000000';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const mine: AgentPipelineVersionOption[] = [
  { id: MINE1, name: 'latest', created_at: '2026-01-01T00:00:00Z' },
  { id: MINE2, name: 'mine-2', created_at: '2026-03-01T00:00:00Z' },
];

function publicVersion(id: string, name: string, state = 'available'): Record<string, unknown> {
  return {
    id,
    name,
    state,
    release_notes: '',
    digest: '',
    published_at: '2026-02-01T00:00:00Z',
    requirements: { items: [], model_class: 'chat', tier: 'low', has_write_tools: false },
  };
}

const reviewRequests: string[] = [];

function serve(): void {
  reviewRequests.length = 0;
  server.use(
    http.get(`${BASE}/elitea_core/marketplace_origin/prompt_lib/${PROJECT}/${APP}`, () =>
      HttpResponse.json({ mode: 'forked', listing_id: LISTING, version_id: PUB1 }),
    ),
    http.get(`${BASE}/elitea_core/marketplace_listing/prompt_lib/${PROJECT}/${LISTING}`, () =>
      HttpResponse.json({
        listing: {},
        versions: [publicVersion(PUB2, 'pub-v2'), publicVersion(PUB_YANKED, 'pub-yanked', 'yanked'), publicVersion(PUB1, 'pub-v1')],
        can_manage: false,
        can_moderate: false,
      }),
    ),
    http.get(`${BASE}/elitea_core/marketplace_upstream/prompt_lib/${PROJECT}/${APP}`, ({ request }) => {
      const id = new URL(request.url).searchParams.get('version_id') ?? '';
      reviewRequests.push(id);
      return HttpResponse.json({
        mode: 'three_way',
        fields: [
          { key: 'instructions', label: 'Instructions', status: 'same', default: 'ours', base: '', theirs: id === PUB2 ? 'public two' : 'public one', ours: '' },
        ],
      });
    }),
    http.get(`${BASE}/elitea_core/version/prompt_lib/${PROJECT}/${APP}/:versionId`, ({ params }) =>
      HttpResponse.json({ id: params['versionId'], instructions: params['versionId'] === MINE2 ? 'fork two' : 'fork one', tools: [] }),
    ),
  );
}

function renderModal(): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <ComparePublicVersionModal open onClose={() => undefined} projectId={PROJECT} applicationId={APP} versions={mine} activeVersionId={MINE2} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  serve();
});
afterEach(() => resetGeneratedClient());

describe('ComparePublicVersionModal', () => {
  it('compares the open fork version with the newest public version it may see', async () => {
    renderModal();
    const modal = await screen.findByTestId('compare-public-modal');
    const panes = await within(modal).findAllByTestId('text-diff-modified');
    expect(panes[0]).toHaveTextContent('fork two');
    expect(panes[1]).toHaveTextContent('public two');
    expect(reviewRequests).toEqual([PUB2]);
  });

  it('never offers a yanked public version', async () => {
    const user = userEvent.setup();
    renderModal();
    await screen.findAllByTestId('text-diff-modified');
    await user.click(screen.getByTestId('compare-public-public-version').parentElement?.querySelector('[role="combobox"]') as HTMLElement);
    const options = (await screen.findAllByRole('option')).map((option) => option.textContent);
    expect(options).toEqual(['pub-v2', 'pub-v1']);
  });

  it('reads another public version through the review when it is picked', async () => {
    const user = userEvent.setup();
    renderModal();
    await screen.findAllByTestId('text-diff-modified');
    await user.click(screen.getByTestId('compare-public-public-version').parentElement?.querySelector('[role="combobox"]') as HTMLElement);
    await user.click(await screen.findByRole('option', { name: 'pub-v1' }));
    await waitFor(() => expect(screen.getAllByTestId('text-diff-modified')[1]).toHaveTextContent('public one'));
    expect(reviewRequests).toContain(PUB1);
  });

  it('says so when the server refuses the public version', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/marketplace_upstream/prompt_lib/${PROJECT}/${APP}`, () =>
        HttpResponse.json({ code: 'version_not_hireable' }, { status: 409 }),
      ),
    );
    renderModal();
    expect(await screen.findByText('Failed to load the versions to compare. Please try again.')).toBeInTheDocument();
  });
});
