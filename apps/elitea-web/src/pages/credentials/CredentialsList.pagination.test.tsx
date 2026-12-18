import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { server } from '../../test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { SidePanelHarness } from '@/test/sidePanelHarness';

import { CredentialsList } from './CredentialsList';
import { renderCredentialsRoute } from './__tests__/testRouter';

const BASE = '/api/v2';
const LIST = `${BASE}/configurations/configurations/:projectId`;

function rows(offset: number, count: number, prefix = 'Credential', type = 'openai') {
  return Array.from({ length: count }, (_, index) => ({
    uid: `${prefix}-${offset + index}`,
    elitea_title: `${prefix} ${offset + index}`,
    type,
  }));
}

function renderList(projectId = '7') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  function Wrapper({ children }: { children: ReactNode }): ReactNode {
    return <QueryClientProvider client={client}><SidePanelHarness>{children}</SidePanelHarness></QueryClientProvider>;
  }
  return renderCredentialsRoute(
    <Wrapper><CredentialsList projectId={projectId} onSelectCredential={vi.fn()} onCreateNew={vi.fn()} /></Wrapper>,
    '/credentials/all',
  );
}

function setup() {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(http.post(`${BASE}/configurations/check_connections/:projectId`, () => HttpResponse.json([])));
}

async function loadMore() {
  const button = await screen.findByRole('button', { name: 'Load more' });
  await waitFor(() => expect(button).toBeEnabled());
  fireEvent.click(button);
}

afterEach(() => resetGeneratedClient());

describe('CredentialsList pagination', () => {
  it('keeps three loaded pages and derives type chips from all loaded rows', async () => {
    setup();
    const offsets: number[] = [];
    server.use(http.get(LIST, ({ request }) => {
      const offset = Number(new URL(request.url).searchParams.get('offset'));
      offsets.push(offset);
      return HttpResponse.json({
        items: rows(offset, offset === 40 ? 1 : 20, 'Credential', offset === 20 ? 'azure' : 'openai'),
        total: 41, limit: 20, offset,
      });
    }));
    renderList();
    await screen.findByText('Credential 0');
    await loadMore();
    await screen.findByText('Credential 39');
    expect(screen.getByText('Credential 0')).toBeInTheDocument();
    await loadMore();
    await screen.findByText('Credential 40');
    expect(screen.getByText('Credential 0')).toBeInTheDocument();
    expect(screen.getByText('Credential 20')).toBeInTheDocument();
    const panel = within(screen.getByTestId('side-panel-tab-filters'));
    expect(panel.getByRole('button', { name: 'Openai (21)' })).toBeInTheDocument();
    expect(panel.getByRole('button', { name: 'Azure (20)' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();
    expect(offsets).toEqual([0, 20, 40]);
  });

  it('starts a new search at offset zero without earlier cards', async () => {
    setup();
    const requests: URL[] = [];
    server.use(http.get(LIST, ({ request }) => {
      const url = new URL(request.url);
      requests.push(url);
      const offset = Number(url.searchParams.get('offset'));
      const searching = url.searchParams.get('query') === 'Target';
      return HttpResponse.json({
        items: searching ? rows(0, 1, 'Target') : rows(offset, 20),
        total: searching ? 1 : 40, limit: 20, offset,
      });
    }));
    renderList();
    await screen.findByText('Credential 0');
    await loadMore();
    await screen.findByText('Credential 20');
    fireEvent.change(screen.getByPlaceholderText('Search credentials'), { target: { value: 'Target' } });
    await screen.findByText('Target 0');
    expect(screen.queryByText('Credential 0')).not.toBeInTheDocument();
    expect(screen.queryByText('Credential 20')).not.toBeInTheDocument();
    expect(requests.filter((url) => url.searchParams.get('query') === 'Target').map((url) => url.searchParams.get('offset'))).toEqual(['0']);
  });

  it('starts a type filter at offset zero and removes the unfiltered pages', async () => {
    setup();
    const filteredOffsets: string[] = [];
    server.use(http.get(LIST, ({ request }) => {
      const url = new URL(request.url);
      const offset = Number(url.searchParams.get('offset'));
      const filtered = url.searchParams.get('type') === 'azure';
      if (filtered) filteredOffsets.push(url.searchParams.get('offset') ?? '');
      return HttpResponse.json({
        items: filtered ? rows(0, 1, 'Filtered', 'azure') : rows(offset, 20, 'Credential', offset === 20 ? 'azure' : 'openai'),
        total: filtered ? 1 : 40, limit: 20, offset,
      });
    }));
    renderList();
    await screen.findByText('Credential 0');
    await loadMore();
    await screen.findByText('Credential 20');
    fireEvent.click(within(screen.getByTestId('side-panel-tab-filters')).getByRole('button', { name: 'Azure (20)' }));
    await screen.findByText('Filtered 0');
    expect(screen.queryByText('Credential 0')).not.toBeInTheDocument();
    expect(screen.queryByText('Credential 20')).not.toBeInTheDocument();
    expect(filteredOffsets).toEqual(['0']);
  });

  it('retains loaded cards after a page failure and retries the same offset', async () => {
    setup();
    let fail = true;
    const offsets: number[] = [];
    server.use(http.get(LIST, ({ request }) => {
      const offset = Number(new URL(request.url).searchParams.get('offset'));
      offsets.push(offset);
      if (offset === 20 && fail) return HttpResponse.json({}, { status: 500 });
      return HttpResponse.json({ items: rows(offset, 20), total: 40, limit: 20, offset });
    }));
    renderList();
    await screen.findByText('Credential 0');
    await loadMore();
    await screen.findByText('The credentials could not be loaded.');
    expect(screen.getByText('Credential 0')).toBeInTheDocument();
    fail = false;
    await loadMore();
    await screen.findByText('Credential 39');
    expect(screen.getByText('Credential 0')).toBeInTheDocument();
    expect(offsets).toEqual([0, 20, 20]);
  });

  it('pages shared credentials after the own list ends without duplicate cards', async () => {
    setup();
    const sharedOffsets: number[] = [];
    server.use(http.get(LIST, ({ request }) => {
      const url = new URL(request.url);
      const offset = Number(url.searchParams.get('offset'));
      const sharedOffset = Number(url.searchParams.get('shared_offset'));
      sharedOffsets.push(sharedOffset);
      return HttpResponse.json({
        items: offset === 0 ? rows(0, 1) : [], total: 1, limit: 20, offset,
        shared: { items: [...rows(0, 1), ...rows(sharedOffset, sharedOffset === 20 ? 1 : 20, 'Shared')], total: 21 },
      });
    }));
    renderList();
    await screen.findByText('Shared 19');
    await loadMore();
    await screen.findByText('Shared 20');
    expect(screen.getAllByText('Credential 0')).toHaveLength(1);
    expect(screen.getByText('Shared 0')).toBeInTheDocument();
    expect(sharedOffsets).toEqual([0, 20]);
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();
  });
});
