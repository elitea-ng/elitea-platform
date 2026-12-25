/*
 * `useCredentialRows` — the rows a credential picker offers.
 *
 * It had no test, and it is the worst kind of thing to leave untested: every
 * one of its branches decides whether a saved credential APPEARS, and a row
 * that does not appear looks exactly like a credential the user never created.
 *
 * The four branches, and what each one costs when it is wrong:
 *
 *  - the PERSONAL query is skipped for public-only pickers, for a viewer with
 *    no personal project, and when the personal project IS the selected one.
 *    Skipping one it should run loses the
 *    user's own credentials; running one it should skip lists a duplicate of
 *    every row under the selected project.
 *  - `configuration_types` filters. An empty list accepts every type — a
 *    filter applied to an empty list would offer nothing at all.
 *  - a row with no title is DROPPED, because the value codec encodes the empty
 *    string as "no selection" and picking such a row silently clears the field.
 *  - `hasFetchedData` must stay false while either query is pending, or a saved
 *    value renders as "not found" for a frame.
 *
 * Driven through MSW against the real configurations endpoint, so the page
 * shape the hook normalises is the one the server sends.
 */
import { QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { createTestQueryClient } from '@/features/toolkits/__tests__/testUtils';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useCredentialRows } from './useCredentialRows';
import type { UseCredentialRowsParams, UseCredentialRowsResult } from './useCredentialRows';

interface WireRow {
  readonly id?: string;
  readonly type: string;
  readonly elitea_title?: string;
  readonly label?: string;
  readonly project_id?: string;
  readonly data?: Record<string, unknown>;
}

interface Page {
  readonly items: readonly WireRow[];
  readonly total: number;
  readonly limit: number;
  readonly offset: number;
  readonly shared?: { readonly items: readonly WireRow[]; readonly total: number };
}

const EMPTY: Page = { items: [], total: 0, limit: 500, offset: 0 };

/** The requests the hook issued, keyed by the project id in the path. */
let requestedProjects: string[] = [];

function servePages(pages: Readonly<Record<string, Page>>): void {
  server.use(
    http.get('/api/v2/configurations/configurations/:projectId', ({ params }) => {
      const projectId = String(params['projectId']);
      requestedProjects.push(projectId);
      return HttpResponse.json(pages[projectId] ?? EMPTY);
    }),
  );
}

beforeEach(() => {
  requestedProjects = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

function renderCredentialRows(
  params: UseCredentialRowsParams,
  personalProjectId: string | undefined,
  basepath?: string,
): { current: UseCredentialRowsResult | undefined } {
  const box: { current: UseCredentialRowsResult | undefined } = { current: undefined };

  function Probe() {
    box.current = useCredentialRows(params);
    return null;
  }

  const rootRoute = createRootRoute({ component: Probe });
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: [basepath ?? '/'] }),
    ...(basepath === undefined ? {} : { basepath }),
    context: {
      auth: {
        getUser: () =>
          personalProjectId === undefined ? {} : { personal_project_id: personalProjectId },
      },
    },
  });

  render(
    <QueryClientProvider client={createTestQueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return box;
}

function params(overrides: Partial<UseCredentialRowsParams> = {}): UseCredentialRowsParams {
  return {
    projectId: '00000001-0000-4000-8001-000000000000',
    section: 'credentials',
    configurationTypes: [],
    onlyPublic: false,
    ...overrides,
  };
}

describe('useCredentialRows', () => {
  it('lists the project rows, its shared rows and the viewer\'s personal rows', async () => {
    servePages({
      '00000001-0000-4000-8001-000000000000': {
        ...EMPTY,
        items: [{ id: '00000001-0000-4000-8001-000000000000', type: 'github', elitea_title: 'Project token', project_id: '00000001-0000-4000-8001-000000000000' }],
        shared: {
          items: [{ id: '00000002-0000-4000-8001-000000000000', type: 'jira', elitea_title: 'Shared jira', project_id: '00000009-0000-4000-8001-000000000000' }],
          total: 1,
        },
      },
      '00000042-0000-4000-8001-000000000000': {
        ...EMPTY,
        items: [{ id: '00000003-0000-4000-8001-000000000000', type: 'github', elitea_title: 'My token', project_id: '00000042-0000-4000-8001-000000000000' }],
      },
    });

    const state = renderCredentialRows(params(), '00000042-0000-4000-8001-000000000000');
    await waitFor(() => expect(state.current?.hasFetchedData).toBe(true));

    expect(state.current?.rows.map((row) => row.eliteaTitle)).toEqual([
      'Project token',
      'Shared jira',
      'My token',
    ]);
    // Only the personal half is marked private — that flag is what the toolkit
    // settings persist beside the title.
    expect(state.current?.rows.map((row) => row.isPrivate)).toEqual([false, false, true]);
    // The row carries the project it BELONGS to, not the selected one.
    expect(state.current?.rows.map((row) => row.ownerProjectId)).toEqual(['00000001-0000-4000-8001-000000000000', '00000009-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000']);
  });

  it('skips the personal query for a public-only picker', async () => {
    servePages({ '00000001-0000-4000-8001-000000000000': EMPTY, '00000042-0000-4000-8001-000000000000': EMPTY });
    const state = renderCredentialRows(params({ onlyPublic: true }), '00000042-0000-4000-8001-000000000000');
    await waitFor(() => expect(state.current?.hasFetchedData).toBe(true));
    expect(requestedProjects).toEqual(['00000001-0000-4000-8001-000000000000']);
  });

  it('skips the personal query when the personal project IS the selected one', async () => {
    // Otherwise every row would be listed twice, once as shared and once as
    // private — the duplicate the baseline's own branch exists to avoid.
    servePages({ '00000042-0000-4000-8001-000000000000': { ...EMPTY, items: [{ id: '00000001-0000-4000-8001-000000000000', type: 'github', elitea_title: 'Mine' }] } });
    const state = renderCredentialRows(params({ projectId: '00000042-0000-4000-8001-000000000000' }), '00000042-0000-4000-8001-000000000000');
    await waitFor(() => expect(state.current?.hasFetchedData).toBe(true));
    expect(requestedProjects).toEqual(['00000042-0000-4000-8001-000000000000']);
    expect(state.current?.rows).toHaveLength(1);
  });

  it('skips the personal query for a viewer with no personal project', async () => {
    servePages({ '00000001-0000-4000-8001-000000000000': EMPTY });
    const state = renderCredentialRows(params(), undefined);
    await waitFor(() => expect(state.current?.hasFetchedData).toBe(true));
    expect(requestedProjects).toEqual(['00000001-0000-4000-8001-000000000000']);
  });

  it('keeps only the accepted configuration types, and accepts every type when none is named', async () => {
    servePages({
      '00000001-0000-4000-8001-000000000000': {
        ...EMPTY,
        items: [
          { id: '00000001-0000-4000-8001-000000000000', type: 'github', elitea_title: 'gh' },
          { id: '00000002-0000-4000-8001-000000000000', type: 'jira', elitea_title: 'jira' },
        ],
      },
    });
    const filtered = renderCredentialRows(
      params({ configurationTypes: ['jira'] }),
      undefined,
    );
    await waitFor(() => expect(filtered.current?.hasFetchedData).toBe(true));
    expect(filtered.current?.rows.map((row) => row.type)).toEqual(['jira']);
  });

  it('drops a row with no usable title rather than offering one that clears the field', async () => {
    servePages({
      '00000001-0000-4000-8001-000000000000': {
        ...EMPTY,
        items: [
          { id: '00000001-0000-4000-8001-000000000000', type: 'github' },
          { id: '00000002-0000-4000-8001-000000000000', type: 'github', elitea_title: '   ' },
          // A title carried in `data` instead of at the top level. The
          // baseline reads both, in this order.
          { id: '00000003-0000-4000-8001-000000000000', type: 'github', data: { title: 'from data' } },
        ],
      },
    });
    const state = renderCredentialRows(params(), undefined);
    await waitFor(() => expect(state.current?.hasFetchedData).toBe(true));
    expect(state.current?.rows.map((row) => row.eliteaTitle)).toEqual(['from data']);
  });

  it('prefers the row\'s own label for the displayed option', async () => {
    servePages({
      '00000001-0000-4000-8001-000000000000': {
        ...EMPTY,
        items: [
          { id: '00000001-0000-4000-8001-000000000000', type: 'github', elitea_title: 'title', label: 'Displayed' },
          { id: '00000002-0000-4000-8001-000000000000', type: 'github', elitea_title: 'title-2', label: '  ' },
        ],
      },
    });
    const state = renderCredentialRows(params(), undefined);
    await waitFor(() => expect(state.current?.hasFetchedData).toBe(true));
    // A blank label falls back to the title; the value the form stores stays
    // the TITLE either way.
    expect(state.current?.rows.map((row) => row.displayLabel)).toEqual(['Displayed', 'title-2']);
    expect(state.current?.rows.map((row) => row.eliteaTitle)).toEqual(['title', 'title-2']);
  });

  /*
   * The address the row's "open in a new tab" action opens (#2134).
   *
   * It must be the credential's own configuration page in Elitea. It used to
   * be the provider address the credential names (`data.base_url`), so the new
   * tab landed on github.com instead of the credential.
   */
  it("points a row's open-in-new-tab action at its Elitea configuration page, never at the provider", async () => {
    servePages({
      '00000001-0000-4000-8001-000000000000': {
        ...EMPTY,
        items: [
          { id: '00000001-0000-4000-8001-000000000000', type: 'github', elitea_title: 'has-base-url', project_id: '00000001-0000-4000-8001-000000000000', data: { base_url: 'https://github.example/api' } },
          { id: '00000002-0000-4000-8001-000000000000', type: 'jira', elitea_title: 'has-url', project_id: '00000001-0000-4000-8001-000000000000', data: { url: 'https://jira.example' } },
          { id: '00000003-0000-4000-8001-000000000000', type: 'github', elitea_title: 'has-neither', project_id: '00000001-0000-4000-8001-000000000000', data: { access_token: '{{secret.x}}' } },
        ],
        shared: { ...EMPTY, items: [{ id: '00000004-0000-4000-8001-000000000000', type: 'github', elitea_title: 'from-elsewhere', project_id: '00000009-0000-4000-8001-000000000000', data: { base_url: 'https://x' } }] },
      },
    });

    const state = renderCredentialRows(params({ onlyPublic: true }), undefined);
    await waitFor(() => expect(state.current?.hasFetchedData).toBe(true));

    const hrefs = state.current?.rows.map((row) => row.credentialUrl);
    expect(hrefs?.slice(0, 3)).toEqual(['/credentials/all/00000001-0000-4000-8001-000000000000', '/credentials/all/00000002-0000-4000-8001-000000000000', '/credentials/all/00000003-0000-4000-8001-000000000000']);
    expect(hrefs?.join(' ')).not.toContain('github.example');
    // Another project's row cannot be opened from this project's editor.
    expect(hrefs?.[3]).toBeUndefined();
  });

  it('issue 3389: the open-in-new-tab address carries the router base path of a deployed build', async () => {
    servePages({ '00000001-0000-4000-8001-000000000000': { ...EMPTY, items: [{ id: '00000001-0000-4000-8001-000000000000', type: 'github', elitea_title: 'mine', project_id: '00000001-0000-4000-8001-000000000000', data: {} }] } });

    const state = renderCredentialRows(params({ onlyPublic: true }), undefined, '/app');
    await waitFor(() => expect(state.current?.hasFetchedData).toBe(true));

    expect(state.current?.rows[0]?.credentialUrl).toBe('/app/credentials/all/00000001-0000-4000-8001-000000000000');
  });

  it('reports no data at all, and issues no request, without a project', async () => {
    servePages({});
    const state = renderCredentialRows(params({ projectId: undefined }), '00000042-0000-4000-8001-000000000000');
    await waitFor(() => expect(state.current).toBeDefined());
    expect(state.current?.hasFetchedData).toBe(false);
    expect(state.current?.rows).toEqual([]);
    expect(requestedProjects).not.toContain('');
  });

  it('refreshes both halves, and only the project half when the personal one is skipped', async () => {
    servePages({ '00000001-0000-4000-8001-000000000000': EMPTY, '00000042-0000-4000-8001-000000000000': EMPTY });
    const both = renderCredentialRows(params(), '00000042-0000-4000-8001-000000000000');
    await waitFor(() => expect(both.current?.hasFetchedData).toBe(true));
    requestedProjects = [];
    both.current?.refresh();
    await waitFor(() => expect(requestedProjects).toEqual(expect.arrayContaining(['00000001-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000'])));

    const projectOnly = renderCredentialRows(params({ onlyPublic: true }), '00000042-0000-4000-8001-000000000000');
    await waitFor(() => expect(projectOnly.current?.hasFetchedData).toBe(true));
    requestedProjects = [];
    projectOnly.current?.refresh();
    await waitFor(() => expect(requestedProjects).toContain('00000001-0000-4000-8001-000000000000'));
    expect(requestedProjects).not.toContain('00000042-0000-4000-8001-000000000000');
  });
});
