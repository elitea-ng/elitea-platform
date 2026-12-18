import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, expect, it } from 'vitest';

import { server } from '../../../test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { useInfiniteConfigurationsList } from './useInfiniteConfigurationsList';

const BASE = '/api/v2';

afterEach(() => resetGeneratedClient());

it('isolates loaded pages by project and refetches them after configuration invalidation', async () => {
  configureGeneratedClient({ baseUrl: BASE });
  let revision = 0;
  const requests: string[] = [];
  server.use(http.get(`${BASE}/configurations/configurations/:projectId`, ({ params, request }) => {
    const projectId = String(params['projectId']);
    const offset = Number(new URL(request.url).searchParams.get('offset'));
    requests.push(`${projectId}:${offset}`);
    return HttpResponse.json({
      items: [{ uid: `${projectId}-${offset}`, type: 'openai', label: `Revision ${revision}` }],
      total: projectId === '7' ? 21 : 1, limit: 20, offset,
    });
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Wrapper({ children }: { children: ReactNode }): ReactNode {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  }
  const { result, rerender } = renderHook(
    ({ projectId }) => useInfiniteConfigurationsList({ projectId, pageSize: 20, includeShared: true }),
    { wrapper: Wrapper, initialProps: { projectId: '7' } },
  );
  await waitFor(() => expect(result.current.isSuccess).toBe(true));
  await act(async () => { await result.current.fetchNextPage(); });
  expect(result.current.data?.pages).toHaveLength(2);
  revision = 1;
  await act(async () => { await client.invalidateQueries({ queryKey: ['credentials', 'configurations'] }); });
  expect(result.current.data?.pages.flatMap((page) => page.items.map((item) => item.label))).toEqual(['Revision 1', 'Revision 1']);
  rerender({ projectId: '8' });
  await waitFor(() => expect(result.current.data?.pages[0]?.items[0]?.uid).toBe('8-0'));
  expect(result.current.data?.pages).toHaveLength(1);
  expect(result.current.hasNextPage).toBe(false);
  expect(requests).toEqual(['7:0', '7:20', '7:0', '7:20', '8:0']);
});
