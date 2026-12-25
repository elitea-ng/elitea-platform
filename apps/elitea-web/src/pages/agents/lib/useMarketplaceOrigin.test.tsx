import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useMarketplaceOrigin } from './useMarketplaceOrigin';

const ORIGIN_PATH = '/api/v2/elitea_core/marketplace_origin/prompt_lib/:projectId/:applicationId';

function wrapper({ children }: { children: ReactNode }) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

let originReads = 0;

beforeEach(() => {
  originReads = 0;
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get(ORIGIN_PATH, () => {
      originReads += 1;
      return HttpResponse.json({ mode: 'installed', listing_id: '00000004-0000-4000-8001-000000000000', listing_name: 'Listing', listing_state: 'published' });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('useMarketplaceOrigin', () => {
  // Issue 3392: every agent opened asked for its origin, and most answered 404 in the console.
  it('issue 3392: asks nothing for an agent whose version meta has no Marketplace origin', async () => {
    const { result } = renderHook(() => useMarketplaceOrigin('1', '00000009-0000-4000-8001-000000000000', [{ meta: { attachment_toolkit_id: '00000003-0000-4000-8001-000000000000' } }, { meta: {} }]), { wrapper });

    // Give a request the chance to go out before asserting none did.
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(originReads).toBe(0);
    expect(result.current).toBeUndefined();
  });

  it('asks nothing while the versions have not loaded', async () => {
    renderHook(() => useMarketplaceOrigin('1', '00000009-0000-4000-8001-000000000000', []), { wrapper });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(originReads).toBe(0);
  });

  it.each([
    ['installed', { origin_kind: 'installed', origin_listing_id: '00000004-0000-4000-8001-000000000000', origin_version_id: '00000002-0000-4000-8001-000000000000' }],
    ['forked from a listing', { origin_kind: 'forked', origin_listing_id: '00000004-0000-4000-8001-000000000000', origin_version_id: '00000002-0000-4000-8001-000000000000' }],
    ['forked from the public project', { parent_entity_id: '00000017-0000-4000-8001-000000000000', parent_project_id: '00000002-0000-4000-8001-000000000000' }],
  ])('reads the origin of an agent %s', async (_label, meta) => {
    const { result } = renderHook(() => useMarketplaceOrigin('1', '00000009-0000-4000-8001-000000000000', [{ meta }]), { wrapper });

    await waitFor(() => expect(result.current?.mode).toBe('installed'));
    expect(originReads).toBe(1);
  });

  it('reads the origin when only an older version carries the origin keys and the open one has none', async () => {
    const versions = [
      { meta: { origin_kind: 'forked', origin_listing_id: '00000004-0000-4000-8001-000000000000', origin_version_id: '00000002-0000-4000-8001-000000000000' } },
      { meta: { attachment_toolkit_id: '00000003-0000-4000-8001-000000000000' } },
    ];
    const { result } = renderHook(() => useMarketplaceOrigin('1', '00000009-0000-4000-8001-000000000000', versions), { wrapper });

    await waitFor(() => expect(result.current?.mode).toBe('installed'));
    expect(originReads).toBe(1);
  });
});
