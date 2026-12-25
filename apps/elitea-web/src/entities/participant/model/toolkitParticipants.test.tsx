import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { server } from '@/test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { toolkitCandidateDisplayName, useToolkitParticipants } from './toolkitParticipants';

const BASE = '/api/v2';

function createWrapper(): { wrapper: ({ children }: { children: ReactNode }) => ReactNode } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  function Wrapper({ children }: { children: ReactNode }): ReactNode {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  }
  return { wrapper: Wrapper };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

function toolkitRow(overrides: Partial<Record<string, unknown>> = {}) {
  return {
    id: 'tk-1',
    type: 'github',
    name: 'Github',
    description: '',
    settings: {},
    meta: {},
    created_at: 't',
    author_id: '00000001-0000-4000-8001-000000000000',
    ...overrides,
  };
}

describe('useToolkitParticipants', () => {
  it('splits toolkits vs. MCPs client-side via isMcpToolkit, and paginates limit/offset for real', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/tools/prompt_lib/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        const url = new URL(request.url);
        if (url.searchParams.get('offset') === '100') {
          return HttpResponse.json({ rows: [toolkitRow({ id: 'tk-2', name: 'Second Page' })], total: 3 });
        }
        return HttpResponse.json({
          rows: [toolkitRow({ id: 'tk-1', name: 'Github', type: 'github' }), toolkitRow({ id: 'mcp-1', name: 'MCP Server', type: 'mcp' })],
          total: 3,
        });
      }),
    );
    const { wrapper } = createWrapper();
    const { result } = renderHook(() => useToolkitParticipants({ projectId: '00000007-0000-4000-8001-000000000000' }), { wrapper });
    await waitFor(() => expect(result.current.total).toBe(3));
    expect(result.current.toolkits.map((t) => t.id)).toEqual(['tk-1']);
    expect(result.current.mcps.map((t) => t.id)).toEqual(['mcp-1']);
    expect(result.current.hasMore).toBe(true);

    act(() => result.current.loadMore());
    await waitFor(() => expect(result.current.toolkits.map((t) => t.id)).toEqual(['tk-2']));
  });

  it('filters both buckets by query client-side via toolkitDisplayName', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/tools/prompt_lib/00000007-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ rows: [toolkitRow({ id: 'tk-1', name: 'Github' }), toolkitRow({ id: 'tk-2', name: 'Jira' })], total: 2 }),
      ),
    );
    const { wrapper } = createWrapper();
    const { result } = renderHook(() => useToolkitParticipants({ projectId: '00000007-0000-4000-8001-000000000000', query: 'git' }), { wrapper });
    await waitFor(() => expect(result.current.total).toBe(2));
    expect(result.current.toolkits.map((t) => t.id)).toEqual(['tk-1']);
  });

  // #4031: a project with more than one page of toolkits. The search used to
  // filter only the first page in the browser, so an older toolkit was
  // "No items found" although the server would have returned it.
  it('sends the typed search to the server, so a toolkit beyond the first page is found', async () => {
    const seen: (string | null)[] = [];
    server.use(
      http.get(`${BASE}/elitea_core/tools/prompt_lib/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        const query = new URL(request.url).searchParams.get('query');
        seen.push(query);
        if (query === 'qa5-files') {
          return HttpResponse.json({ rows: [toolkitRow({ id: 'tk-old', name: 'qa5-files-12101450' })], total: 1 });
        }
        return HttpResponse.json({ rows: [toolkitRow({ id: 'tk-new', name: 'Newest' })], total: 104 });
      }),
    );
    const { wrapper } = createWrapper();
    const { result } = renderHook(() => useToolkitParticipants({ projectId: '00000007-0000-4000-8001-000000000000', query: '  QA5-Files ' }), { wrapper });
    await waitFor(() => expect(result.current.toolkits.map((t) => t.id)).toEqual(['tk-old']));
    expect(seen).toEqual(['qa5-files']);
  });

  it('starts a new search from the first page', async () => {
    const offsets: (string | null)[] = [];
    server.use(
      http.get(`${BASE}/elitea_core/tools/prompt_lib/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        const url = new URL(request.url);
        offsets.push(`${url.searchParams.get('query') ?? ''}@${url.searchParams.get('offset') ?? ''}`);
        return HttpResponse.json({ rows: [toolkitRow({ id: `tk-${offsets.length}`, name: 'Jira' })], total: 300 });
      }),
    );
    const { wrapper } = createWrapper();
    const { result, rerender } = renderHook(({ query }) => useToolkitParticipants({ projectId: '00000007-0000-4000-8001-000000000000', query }), {
      wrapper,
      initialProps: { query: '' },
    });
    await waitFor(() => expect(result.current.hasMore).toBe(true));
    act(() => result.current.loadMore());
    await waitFor(() => expect(offsets).toContain('@100'));
    rerender({ query: 'jira' });
    await waitFor(() => expect(offsets).toContain('jira@0'));
    expect(offsets).not.toContain('jira@100');
  });

  it('never shows another project’s toolkits while the new project loads', async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => { release = resolve; });
    server.use(
      http.get(`${BASE}/elitea_core/tools/prompt_lib/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json({ rows: [toolkitRow({ id: 'tk-7', name: 'Seven' })], total: 1 })),
      http.get(`${BASE}/elitea_core/tools/prompt_lib/00000009-0000-4000-8001-000000000000`, async () => {
        await gate;
        return HttpResponse.json({ rows: [], total: 0 });
      }),
    );
    const { wrapper } = createWrapper();
    const { result, rerender } = renderHook(({ projectId }) => useToolkitParticipants({ projectId }), {
      wrapper,
      initialProps: { projectId: '00000007-0000-4000-8001-000000000000' },
    });
    await waitFor(() => expect(result.current.toolkits.map((t) => t.id)).toEqual(['tk-7']));
    rerender({ projectId: '00000009-0000-4000-8001-000000000000' });
    expect(result.current.toolkits).toEqual([]);
    release();
    await waitFor(() => expect(result.current.isLoading).toBe(false));
  });

  it('sends no query parameter when the search is blank', async () => {
    const queries: boolean[] = [];
    server.use(
      http.get(`${BASE}/elitea_core/tools/prompt_lib/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        queries.push(new URL(request.url).searchParams.has('query'));
        return HttpResponse.json({ rows: [], total: 0 });
      }),
    );
    const { wrapper } = createWrapper();
    const { result } = renderHook(() => useToolkitParticipants({ projectId: '00000007-0000-4000-8001-000000000000', query: '   ' }), { wrapper });
    await waitFor(() => expect(result.current.isLoading).toBe(false));
    expect(queries).toEqual([false]);
  });
});

describe('toolkitCandidateDisplayName', () => {
  /**
   * Regression test: this function is a deliberate duplicate of
   * `entities/toolkit/model/selectors.ts`'s `toolkitDisplayName` (see this
   * file's own header). That canonical version's fallback chain is
   * name -> raw toolkit_name field -> settings.elitea_title ->
   * settings.configuration_title -> capitalized type. This duplicate
   * originally skipped the toolkit_name step, so a toolkit with an empty
   * `name` but a real raw `toolkit_name` field fell straight through to
   * elitea_title/configuration_title/type instead — found by adversarial
   * verify against the canonical function's real behaviour.
   */
  it('falls back through toolkit_name before settings.elitea_title, matching entities/toolkit’s toolkitDisplayName', () => {
    expect(
      toolkitCandidateDisplayName({
        id: 't1',
        name: '',
        type: 'github',
        toolkit_name: 'Raw Toolkit Name',
        settings: { elitea_title: 'Elitea Title' },
      }),
    ).toBe('Raw Toolkit Name');
  });

  it('falls back to settings.elitea_title when both name and toolkit_name are empty', () => {
    expect(
      toolkitCandidateDisplayName({
        id: 't1',
        name: '',
        type: 'github',
        toolkit_name: '',
        settings: { elitea_title: 'Elitea Title' },
      }),
    ).toBe('Elitea Title');
  });
});
