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
let members: { id: string; name: string; email: string; roles: string[] }[] = [];
let failFor: string | undefined;

beforeEach(() => {
  puts = [];
  failFor = undefined;
  members = [
    { id: '3', name: 'Ann', email: 'ann@x.io', roles: ['admin', 'system'] },
    { id: '4', name: 'Bob', email: 'bob@x.io', roles: ['editor', 'system'] },
    { id: '5', name: 'Cy', email: 'cy@x.io', roles: ['editor'] },
  ];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('/api/v2/console/users/default/:projectId', ({ request }) => {
      const offset = Number(new URL(request.url).searchParams.get('offset') ?? 0);
      return HttpResponse.json({ rows: members.slice(offset, offset + 1000), total: members.length });
    }),
    http.put('/api/v2/console/users/default/:projectId', async ({ request }) => {
      const body = (await request.json()) as Record<string, unknown>;
      puts.push(body);
      if (failFor !== undefined && body['userId'] === failFor) return HttpResponse.json({ error: 'refused' }, { status: 500 });
      return HttpResponse.json({ msg: 'roles updated' });
    }),
  );
});
afterEach(() => resetGeneratedClient());

function wrapper({ children }: { readonly children: ReactNode }): ReactNode {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

function setup(onError: (error: unknown) => void = () => undefined) {
  return renderHook(
    () => useBatchEditUsers({ userIds: ['3', '4', '5'], projectId: '00000002-0000-4000-8001-000000000000', onSuccess: () => undefined, onError }),
    { wrapper },
  );
}

const OFFERED = ['admin', 'editor', 'viewer'];

describe('batch role edit', () => {
  it('keeps the roles a member holds that the dialog does not offer, and none for a member without', async () => {
    const { result } = setup();
    act(() => result.current.saveUsers(['viewer'], OFFERED));
    await waitFor(() => expect(puts).toHaveLength(2));
    const byUsers = Object.fromEntries(puts.map((body) => [String(body['userId']), body['roles']]));
    expect(byUsers['3,4']).toEqual(['viewer', 'system']);
    expect(byUsers['5']).toEqual(['viewer']);
  });

  it('reads the roles at save time, so a role another admin just changed is not overwritten', async () => {
    const { result } = setup();
    // Between opening the dialog and saving, another admin gave Cy the system role.
    members[2] = { id: '5', name: 'Cy', email: 'cy@x.io', roles: ['editor', 'system'] };
    act(() => result.current.saveUsers(['viewer'], OFFERED));
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]).toMatchObject({ userId: '3,4,5', roles: ['viewer', 'system'] });
  });

  it('names who was changed and who was not when one request fails', async () => {
    failFor = '5';
    let caught: unknown;
    const { result } = setup((error) => {
      caught = error;
    });
    act(() => result.current.saveUsers(['viewer'], OFFERED));
    await waitFor(() => expect(caught).toBeInstanceOf(Error));
    expect(puts).toHaveLength(2);
    const message = (caught as Error).message;
    expect(message).toContain('Roles were changed for: Ann, Bob.');
    expect(message).toContain('Roles were NOT changed for: Cy.');
  });

  it('finds a selected member on a later page of the member list', async () => {
    members = Array.from({ length: 1100 }, (_, index) => ({
      id: String(index + 1), name: `M${String(index + 1)}`, email: `m${String(index + 1)}@x.io`,
      roles: index + 1 === 1050 ? ['editor', 'system'] : ['editor'],
    }));
    const { result } = renderHook(
      () => useBatchEditUsers({ userIds: ['5', '1050'], projectId: '00000002-0000-4000-8001-000000000000', onSuccess: () => undefined, onError: () => undefined }),
      { wrapper },
    );
    act(() => result.current.saveUsers(['viewer'], OFFERED));
    await waitFor(() => expect(puts).toHaveLength(2));
    const byUsers = Object.fromEntries(puts.map((body) => [String(body['userId']), body['roles']]));
    expect(byUsers['1050']).toEqual(['viewer', 'system']);
    expect(byUsers['5']).toEqual(['viewer']);
  });
});
