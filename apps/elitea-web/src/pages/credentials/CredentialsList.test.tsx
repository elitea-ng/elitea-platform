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

/** The list under a router (its search is the URL's `query`) and a side panel (its type filter is a Filters tab). */
function renderList(ui: ReactNode, initialPath = '/credentials/all') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return renderCredentialsRoute(
    <QueryClientProvider client={client}>
      <SidePanelHarness>{ui}</SidePanelHarness>
    </QueryClientProvider>,
    initialPath,
  );
}

afterEach(() => {
  resetGeneratedClient();
});

describe('CredentialsList', () => {
  it('shows the empty-state message when there are no credentials', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json({ items: [], total: 0, limit: 20, offset: 0 })));
    server.use(http.post(`${BASE}/configurations/check_connections/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json([])));
    renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={vi.fn()}
        onCreateNew={vi.fn()}
      />,
    );
    expect(await screen.findByText('No credentials yet')).toBeInTheDocument();
  });

  // A FAILED LIST IS NOT AN EMPTY LIST. Before this branch existed, a 403 fell
  // through to "No credentials yet". The screen reported an empty
  // project when the request never returned a list. That is what a live
  // deployment showed while every GET of the list answered 403.
  it('reports a forbidden list as an error, not as an empty project', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ error: 'insufficient permissions' }, { status: 403 }),
      ),
    );
    renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={vi.fn()}
        onCreateNew={vi.fn()}
      />,
    );
    expect(
      await screen.findByText('You do not have permission to read the credentials of this project.'),
    ).toBeInTheDocument();
    expect(screen.queryByText('No credentials yet')).not.toBeInTheDocument();
  });

  it('reports any other list failure as an error, not as an empty project', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ error: 'list failed' }, { status: 500 }),
      ),
    );
    renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={vi.fn()}
        onCreateNew={vi.fn()}
      />,
    );
    expect(await screen.findByText('The credentials could not be loaded.')).toBeInTheDocument();
    expect(screen.queryByText('No credentials yet')).not.toBeInTheDocument();
  });

  it('shows the "nothing found" message when a search yields no rows', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json({ items: [], total: 0, limit: 20, offset: 0 })));
    const { router } = renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={vi.fn()}
        onCreateNew={vi.fn()}
      />,
    );
    fireEvent.change(await screen.findByPlaceholderText('Search credentials'), { target: { value: 'nope' } });
    expect(await screen.findByText('Nothing found.')).toBeInTheDocument();
    expect(router.state.location.search).toMatchObject({ query: 'nope' });
  });

  it('renders loaded credentials, sorted pinned-first, with a type/scope subtitle, and fires ACT-039 batch validation on load', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({
          items: [
            { uid: 'a', type: 'openai', elitea_title: 'A cred', is_pinned: false },
            { uid: 'b', type: 'azure', elitea_title: 'B cred', is_pinned: true },
          ],
          total: 2,
          limit: 20,
          offset: 0,
          shared: { items: [], total: 0 },
        }),
      ),
    );
    let batchCalled = false;
    server.use(
      http.post(`${BASE}/configurations/check_connections/00000007-0000-4000-8001-000000000000`, () => {
        batchCalled = true;
        return HttpResponse.json([]);
      }),
    );
    renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={vi.fn()}
        onCreateNew={vi.fn()}
      />,
    );
    expect(await screen.findByText('B cred')).toBeInTheDocument();
    const rows = screen.getAllByRole('button').map((el) => el.textContent ?? '');
    const bIndex = rows.findIndex((text) => text.includes('B cred'));
    const aIndex = rows.findIndex((text) => text.includes('A cred'));
    expect(bIndex).toBeLessThan(aIndex);
    await waitFor(() => expect(batchCalled).toBe(true));
  });

  it('calls onSelectCredential when a row is clicked', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ items: [{ uid: 'a', type: 'openai', elitea_title: 'A cred' }], total: 1, limit: 20, offset: 0 }),
      ),
    );
    server.use(http.post(`${BASE}/configurations/check_connections/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json([])));
    const onSelectCredential = vi.fn();
    renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={onSelectCredential}
        onCreateNew={vi.fn()}
      />,
    );
    fireEvent.click(await screen.findByText('A cred'));
    expect(onSelectCredential).toHaveBeenCalledWith('a');
  });

  it('calls onCreateNew from the New credential button', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json({ items: [], total: 0, limit: 20, offset: 0 })));
    const onCreateNew = vi.fn();
    renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={vi.fn()}
        onCreateNew={onCreateNew}
      />,
    );
    fireEvent.click(await screen.findByRole('button', { name: 'New credential' }));
    expect(onCreateNew).toHaveBeenCalledTimes(1);
  });

  it('shows "Load more" while more rows exist, and advances the page when clicked', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    const offsets: string[] = [];
    server.use(
      http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        offsets.push(new URL(request.url).searchParams.get('offset') ?? '');
        return HttpResponse.json({
          items: [{ uid: 'a', type: 'openai', elitea_title: 'A cred' }],
          total: 40,
          limit: 20,
          offset: 0,
        });
      }),
    );
    server.use(http.post(`${BASE}/configurations/check_connections/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json([])));
    renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={vi.fn()}
        onCreateNew={vi.fn()}
      />,
    );
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
    await waitFor(() => expect(offsets).toContain('20'));
  });

  // #3778: "Load more" used to swap the shown page for the next one.
  it('"Load more" adds the next page under the cards already shown, own and shared', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    const shared: string[] = [];
    server.use(
      http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        const params = new URL(request.url).searchParams;
        const offset = Number(params.get('offset'));
        shared.push(params.get('shared_offset') ?? '');
        return HttpResponse.json({
          items: [{ uid: `own-${offset}`, type: 'openai', elitea_title: `Own ${offset}` }],
          total: 40,
          limit: 20,
          offset,
          shared: { items: [{ uid: `sh-${offset}`, type: 'azure', elitea_title: `Shared ${offset}`, shared: true }], total: 40 },
        });
      }),
    );
    server.use(http.post(`${BASE}/configurations/check_connections/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json([])));
    renderList(<CredentialsList projectId={'00000007-0000-4000-8001-000000000000'} onSelectCredential={vi.fn()} onCreateNew={vi.fn()} />);
    expect(await screen.findByText('Own 0')).toBeInTheDocument();
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
    expect(await screen.findByText('Own 20')).toBeInTheDocument();
    expect(screen.getByText('Own 0')).toBeInTheDocument();
    expect(screen.getByText('Shared 0')).toBeInTheDocument();
    expect(screen.getByText('Shared 20')).toBeInTheDocument();
    expect(shared).toEqual(['0', '20']);
    expect(screen.queryByRole('button', { name: 'Load more' })).toBeNull();
  });

  it('keeps the loaded cards when a later page fails, and retries that page', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    let failNext = true;
    server.use(
      http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        const offset = Number(new URL(request.url).searchParams.get('offset'));
        if (offset === 20 && failNext) return HttpResponse.json({ error: 'boom' }, { status: 500 });
        return HttpResponse.json({ items: [{ uid: `own-${offset}`, type: 'openai', elitea_title: `Own ${offset}` }], total: 40, limit: 20, offset });
      }),
    );
    server.use(http.post(`${BASE}/configurations/check_connections/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json([])));
    renderList(<CredentialsList projectId={'00000007-0000-4000-8001-000000000000'} onSelectCredential={vi.fn()} onCreateNew={vi.fn()} />);
    await screen.findByText('Own 0');
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded');
    expect(screen.getByText('Own 0')).toBeInTheDocument();
    failNext = false;
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    expect(await screen.findByText('Own 20')).toBeInTheDocument();
    expect(screen.getByText('Own 0')).toBeInTheDocument();
  });

  it('toggling a type filter re-fetches with the type param and resets to page 0', async () => {
    configureGeneratedClient({ baseUrl: BASE });
    const urls: string[] = [];
    server.use(
      http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        urls.push(request.url);
        return HttpResponse.json({
          items: [
            { uid: 'a', type: 'openai', elitea_title: 'A cred' },
            { uid: 'b', type: 'azure', elitea_title: 'B cred' },
          ],
          total: 2,
          limit: 20,
          offset: 0,
        });
      }),
    );
    server.use(http.post(`${BASE}/configurations/check_connections/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json([])));
    renderList(
      <CredentialsList
        projectId={'00000007-0000-4000-8001-000000000000'}
        onSelectCredential={vi.fn()}
        onCreateNew={vi.fn()}
      />,
    );
    await screen.findByText('A cred');
    fireEvent.click(await within(screen.getByTestId('side-panel-tab-filters')).findByRole('button', { name: 'Openai (1)' }));
    await waitFor(() => expect(urls.some((u) => u.includes('type=openai'))).toBe(true));
  });
});
