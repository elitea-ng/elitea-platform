import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useToolkitDetail } from './useToolkitDetail';

function wrapper({ children }: { children: ReactNode }) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

const guid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

function toolkitRow(id: string, type = 'github') {
  return { id, type, name: `toolkit-${id}`, description: '', settings: {}, meta: {}, created_at: '2026-01-01T00:00:00Z', author_id: '00000001-0000-4000-8001-000000000000' };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('useToolkitDetail', () => {
  it('reads the one toolkit by id from the single-toolkit route', async () => {
    const paths: string[] = [];
    server.use(
      http.get('/api/v2/elitea_core/tool/prompt_lib/:projectId/:toolkitId', ({ request, params }) => {
        paths.push(new URL(request.url).pathname);
        return HttpResponse.json(toolkitRow(String(params['toolkitId']), 'jira'));
      }),
    );

    const { result } = renderHook(() => useToolkitDetail(guid(1), guid(2)), { wrapper });

    await waitFor(() => expect(result.current.detail?.id).toBe(guid(2)));
    expect(result.current.detail?.type).toBe('jira');
    expect(result.current.isMissing).toBe(false);
    expect(paths).toEqual([`/api/v2/elitea_core/tool/prompt_lib/${guid(1)}/${guid(2)}`]);
  });

  /*
   * Issue 3390: the detail used to be found inside the first list page (100
   * rows), so toolkit 101 and later — and any toolkit a new tab looked for in
   * the wrong page — read as absent and the editor redirected to the list.
   */
  it('issue 3390: opens a toolkit that is not on the first page of the project list', async () => {
    server.use(
      http.get('/api/v2/elitea_core/tools/prompt_lib/:projectId', () =>
        HttpResponse.json({ rows: Array.from({ length: 100 }, (_, index) => toolkitRow(guid(index + 1))), total: 150 }),
      ),
      http.get('/api/v2/elitea_core/tool/prompt_lib/:projectId/:toolkitId', ({ params }) =>
        params['toolkitId'] === guid(131) ? HttpResponse.json(toolkitRow(guid(131))) : HttpResponse.json({ error: 'not found' }, { status: 404 }),
      ),
    );

    const { result } = renderHook(() => useToolkitDetail(guid(1), guid(131)), { wrapper });

    await waitFor(() => expect(result.current.detail?.id).toBe(guid(131)));
    expect(result.current.isMissing).toBe(false);
  });

  it('reports a missing toolkit only on the server 404, so the editor can return to the list', async () => {
    server.use(
      http.get('/api/v2/elitea_core/tool/prompt_lib/:projectId/:toolkitId', () => HttpResponse.json({ error: 'not found' }, { status: 404 })),
    );

    const { result } = renderHook(() => useToolkitDetail('proj-1', '999'), { wrapper });

    await waitFor(() => expect(result.current.isMissing).toBe(true));
    expect(result.current.detail).toBeUndefined();
  });

  it('does not call a failed read for another reason missing', async () => {
    server.use(
      http.get('/api/v2/elitea_core/tool/prompt_lib/:projectId/:toolkitId', () => HttpResponse.json({ error: 'boom' }, { status: 500 })),
    );

    const { result } = renderHook(() => useToolkitDetail('proj-1', '5'), { wrapper });

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.isMissing).toBe(false);
  });

  it('does not fetch while projectId or toolkitId is undefined', () => {
    const { result } = renderHook(() => useToolkitDetail(undefined, '00000001-0000-4000-8001-000000000000'), { wrapper });
    expect(result.current.isFetching).toBe(false);
    expect(result.current.detail).toBeUndefined();
    expect(result.current.isMissing).toBe(false);
  });
});
