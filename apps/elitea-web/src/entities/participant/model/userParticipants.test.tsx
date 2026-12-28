import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { server } from '@/test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { useUserParticipants } from './userParticipants';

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

describe('useUserParticipants', () => {
  it('narrows the rows it holds by name and e-mail while the server answers', async () => {
    server.use(
      http.get(`${BASE}/console/users/default/00000007-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({
          rows: [
            { id: '1', email: 'alice@example.com', name: 'Alice', roles: [] },
            { id: '2', email: 'bob@example.com', name: 'Bob', roles: [] },
          ],
          total: 2,
        }),
      ),
    );
    const { wrapper } = createWrapper();
    const { result } = renderHook(() => useUserParticipants({ projectId: '00000007-0000-4000-8001-000000000000', query: 'ali' }), { wrapper });
    await waitFor(() => expect(result.current.rows).toHaveLength(1));
    expect(result.current.rows.map((r) => r.name)).toEqual(['Alice']);
  });

  it('stays disabled when projectId is undefined', () => {
    const { wrapper } = createWrapper();
    const { result } = renderHook(() => useUserParticipants({ projectId: undefined }), { wrapper });
    expect(result.current.isFetching).toBe(false);
  });

  /** The server's own behaviour: 20 rows without a `limit`, at most 1000, and a search over everybody. */
  function serveMembers(count: number): string[] {
    const members = Array.from({ length: count }, (_, i) => ({ id: String(i + 1), email: `person${i + 1}@example.test`, name: i === 0 ? '' : `Person ${i + 1}`, roles: [] }));
    const asked: string[] = [];
    server.use(
      http.get(`${BASE}/console/users/default/00000007-0000-4000-8001-000000000000`, ({ request }) => {
        const params = new URL(request.url).searchParams;
        asked.push(params.toString());
        const search = params.get('search') ?? '';
        const found = members.filter((member) => member.email.includes(search) || member.name.toLowerCase().includes(search));
        const offset = Number(params.get('offset') ?? 0);
        return HttpResponse.json({ rows: found.slice(offset, offset + Math.min(Number(params.get('limit') ?? 20), 1000)), total: found.length });
      }),
    );
    return asked;
  }

  it('lists more than the server default of 20 and says when there are more people (issue 4456)', async () => {
    serveMembers(45);
    const { wrapper } = createWrapper();
    const { result } = renderHook(() => useUserParticipants({ projectId: '00000007-0000-4000-8001-000000000000' }), { wrapper });
    await waitFor(() => expect(result.current.rows).toHaveLength(45));
    expect(result.current.hasMore).toBe(false);
  });

  it('finds a person beyond the first page by asking the server (issue 4456)', async () => {
    const asked = serveMembers(450);
    const { wrapper } = createWrapper();
    const { result, rerender } = renderHook(({ query }) => useUserParticipants({ projectId: '00000007-0000-4000-8001-000000000000', query }), { wrapper, initialProps: { query: '' } });
    await waitFor(() => expect(result.current.hasMore).toBe(true));
    expect(result.current.total).toBe(450);
    rerender({ query: 'person432@' });
    await waitFor(() => expect(result.current.rows.map((row) => row.id)).toEqual(['432']));
    expect(asked).toContain('limit=100&search=person432%40');
  });

  it('reads every member, page by page, for "Whole team" (issue 4456)', async () => {
    serveMembers(2300);
    const { wrapper } = createWrapper();
    const { result } = renderHook(() => useUserParticipants({ projectId: '00000007-0000-4000-8001-000000000000' }), { wrapper });
    const everyone = await result.current.readAll();
    expect(everyone).toHaveLength(2300);
    expect(new Set(everyone.map((row) => row.id)).size).toBe(2300);
  });
});
