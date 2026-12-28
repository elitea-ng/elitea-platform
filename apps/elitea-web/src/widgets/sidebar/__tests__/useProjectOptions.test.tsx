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
    http.get('/api/v2/projects/project/default', ({ request }) => {
      asked.push(new URL(request.url).search);
      return HttpResponse.json([{ id: '00000002-0000-4000-8001-000000000000', name: 'Acme', suspended: false }]);
    }),
  );
});
afterEach(() => resetGeneratedClient());

// The list is asked for only when the public project, which sets its order, is known. The request names no project.
describe('useProjectOptions', () => {
  it('asks once the public project is known, without naming it', async () => {
    const { result } = renderHook(() => useProjectOptions('00000011-0000-4000-8001-000000000000'), { wrapper });
    await waitFor(() => expect(result.current.projects).toHaveLength(1));
    expect(asked).toEqual(['']);
  });

  it('does not ask while the public project is not known yet', async () => {
    const { result } = renderHook(() => useProjectOptions(''), { wrapper });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(result.current.projects).toHaveLength(0);
    expect(asked).toEqual([]);
  });

  it('does not ask with text that is not an id', async () => {
    const { result } = renderHook(() => useProjectOptions('abc'), { wrapper });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(result.current.projects).toHaveLength(0);
    expect(asked).toEqual([]);
  });
});
