import type { ReactNode } from 'react';

import { renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useProjectOptions } from '../api/useProjectOptions';

const wrapper = ({ children }: { readonly children: ReactNode }): ReactNode => <AppProviders>{children}</AppProviders>;
let asked: string[] = [];

beforeEach(() => {
  asked = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('/api/v2/projects/project/default/:publicProjectId', ({ params }) => {
      asked.push(String(params['publicProjectId']));
      return HttpResponse.json([{ id: 2, name: 'Acme', suspended: false }]);
    }),
  );
});
afterEach(() => resetGeneratedClient());

// The list is asked for with the public project as a number; before it is known it is 0, as it always was.
describe('useProjectOptions', () => {
  it('asks with the number of the public project', async () => {
    const { result } = renderHook(() => useProjectOptions('11'), { wrapper });
    await waitFor(() => expect(result.current.projects).toHaveLength(1));
    expect(asked).toEqual(['11']);
  });

  it('asks with 0 while the public project is not known yet', async () => {
    const { result } = renderHook(() => useProjectOptions(''), { wrapper });
    await waitFor(() => expect(result.current.projects).toHaveLength(1));
    expect(asked).toEqual(['0']);
  });

  it('does not ask with text that is not an id', async () => {
    const { result } = renderHook(() => useProjectOptions('abc'), { wrapper });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(result.current.projects).toHaveLength(0);
    expect(asked).toEqual([]);
  });
});
