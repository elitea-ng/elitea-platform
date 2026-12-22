/**
 * The server REPLACES a user's role set, so a batch edit must send back the roles a
 * member holds that the dialog does not offer (the internal `system` role).
 */
import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useBatchEditUsers } from './useEditUser';

let puts: Record<string, unknown>[] = [];

beforeEach(() => {
  puts = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.put('/api/v2/admin/users/default/:projectId', async ({ request }) => {
      puts.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ msg: 'roles updated' });
    }),
  );
});
afterEach(() => resetGeneratedClient());

function wrapper({ children }: { readonly children: ReactNode }): ReactNode {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

describe('batch role edit', () => {
  it('keeps the roles a member holds that the dialog does not offer', async () => {
    const { result } = renderHook(
      () => useBatchEditUsers({ userIds: ['3', '4', '5'], projectId: '2', onSuccess: () => undefined, onError: () => undefined }),
      { wrapper },
    );
    act(() => result.current.saveUsers(['viewer'], { '3': ['system'], '4': ['system'] }));
    await waitFor(() => expect(puts).toHaveLength(2));
    const byUsers = Object.fromEntries(puts.map((body) => [String(body['userId']), body['roles']]));
    expect(byUsers['3,4']).toEqual(['viewer', 'system']);
    expect(byUsers['5']).toEqual(['viewer']);
  });
});
