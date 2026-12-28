/**
 * `useIsPublicProject` / `usePublicProjectStatus` (#3962): the server's
 * `public_project_id` wins, the build-time copy is the fallback, and the answer
 * says whether it is final.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { HttpResponse, http } from 'msw';
import type { ReactNode } from 'react';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import * as runtimeConfig from '@/shared/config';
import { server } from '@/test/setup';

import { useIsPublicProject, usePublicProjectStatus } from './usePublicProjectId';

const SETTINGS_URL = '*/elitea_core/platform_settings/prompt_lib';

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  // The e2e stack's shape: the image says 99, the server says 1.
  vi.spyOn(runtimeConfig, 'getConfig').mockReturnValue({
    status: 'ok',
    config: {
      vite_server_url: '/api/v2',
      vite_base_uri: '/',
      vite_public_project_id: '00000099-0000-4000-8001-000000000000',
      allow_project_own_llms: false,
    },
  });
});

afterEach(() => {
  vi.restoreAllMocks();
  resetGeneratedClient();
});

describe('useIsPublicProject', () => {
  it('prefers the server id over the build-time id', async () => {
    server.use(http.get(SETTINGS_URL, () => HttpResponse.json({ public_project_id: '00000001-0000-4000-8001-000000000000' })));
    const server1 = renderHook(() => useIsPublicProject('00000001-0000-4000-8001-000000000000'), { wrapper });
    const image99 = renderHook(() => useIsPublicProject('00000099-0000-4000-8001-000000000000'), { wrapper });
    await waitFor(() => {
      expect(server1.result.current).toBe(true);
    });
    expect(image99.result.current).toBe(false);
  });

  it('falls back to the build-time id when the server cannot answer', async () => {
    server.use(http.get(SETTINGS_URL, () => HttpResponse.json({ error: 'down' }, { status: 500 })));
    const { result } = renderHook(() => usePublicProjectStatus('00000099-0000-4000-8001-000000000000'), { wrapper });
    await waitFor(() => {
      expect(result.current.settled).toBe(true);
    });
    expect(result.current.isPublic).toBe(true);
  });
});

describe('usePublicProjectStatus', () => {
  it('is not settled while the server is still answering', async () => {
    server.use(http.get(SETTINGS_URL, () => HttpResponse.json({ public_project_id: '00000001-0000-4000-8001-000000000000' })));
    const { result } = renderHook(() => usePublicProjectStatus('00000001-0000-4000-8001-000000000000'), { wrapper });
    expect(result.current.settled).toBe(false);
    await waitFor(() => {
      expect(result.current.settled).toBe(true);
    });
    expect(result.current.isPublic).toBe(true);
  });
});
