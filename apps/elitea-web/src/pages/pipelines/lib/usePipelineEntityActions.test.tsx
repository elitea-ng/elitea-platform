import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getListApplicationsQueryKey } from '@/shared/api/generated/applications/applications';
import { getDeleteApplicationMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { usePipelineEntityActions } from './usePipelineEntityActions';

const navigate = vi.fn();
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => navigate,
}));

beforeEach(() => {
  navigate.mockReset();
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('usePipelineEntityActions', () => {
  it("issue 3394: deleting the pipeline marks the project's cached lists stale before leaving for the list", async () => {
    server.use(getDeleteApplicationMockHandler());
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const listKey = getListApplicationsQueryKey('7', { limit: 20, offset: 0 });
    queryClient.setQueryData(listKey, { data: { rows: [{ id: 5, name: 'My pipeline' }], total: 1 }, status: 200 });
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
    const onDeleteError = vi.fn();

    const { result } = renderHook(
      () =>
        usePipelineEntityActions({
          projectId: '7',
          applicationId: '5',
          name: 'My pipeline',
          versionId: undefined,
          tab: 'all',
          onExportError: vi.fn(),
          onDeleteError,
        }),
      { wrapper },
    );

    await act(async () => {
      await result.current.deletePipeline();
    });

    expect(onDeleteError).not.toHaveBeenCalled();
    expect(queryClient.getQueryState(listKey)?.isInvalidated).toBe(true);
    expect(navigate).toHaveBeenCalledWith({ to: '/pipelines/$tab', params: { tab: 'all' } });
  });
});
