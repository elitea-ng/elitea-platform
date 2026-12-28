import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, EliteaApiError, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { ChatParticipantType } from '../../model/constants';
import { useFetchParticipantDetails } from './useFetchParticipantDetails';

const PUBLIC_PROJECT_ID = '00000099-0000-4000-8001-000000000000';
const PRIVATE_PROJECT_ID = '00000002-0000-4000-8001-000000000000';
const APP_ID = '00000143-0000-4000-8001-000000000000';
const VERSION_ID = '00000164-0000-4000-8001-000000000000';

function createWrapper(queryClient: QueryClient) {
  return function Wrapper({ children }: { readonly children: ReactNode }) {
    return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
  };
}

function makeQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        gcTime: 0,
      },
    },
  });
}

let platformSettingsRequests = 0;

async function waitForPlatformSettings(): Promise<void> {
  await waitFor(() => {
    expect(platformSettingsRequests).toBeGreaterThan(0);
  });
}

beforeEach(() => {
  platformSettingsRequests = 0;
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/elitea_core/platform_settings/prompt_lib', () => {
      platformSettingsRequests += 1;
      return HttpResponse.json({ public_project_id: PUBLIC_PROJECT_ID });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('useFetchParticipantDetails', () => {
  it('reads draft app details from the project-scoped route for a public-project member without calling /public_application/.../undefined', async () => {
    const requested: string[] = [];
    server.use(
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({
          id: APP_ID,
          name: 'Draft Agent',
          versions: [{ id: VERSION_ID, name: 'draft-v1', status: 'draft' }],
          version_details: { id: VERSION_ID, status: 'draft' },
        });
      }),
      http.get('*/elitea_core/public_application/prompt_lib/*', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ id: APP_ID }, { status: 404 });
      }),
    );

    const queryClient = makeQueryClient();
    const { result } = renderHook(() => useFetchParticipantDetails(), { wrapper: createWrapper(queryClient) });
    await waitForPlatformSettings();

    const details = await result.current.fetchOriginalDetails(
      ChatParticipantType.Applications,
      APP_ID,
      PUBLIC_PROJECT_ID,
    );

    expect(details['name']).toBe('Draft Agent');
    expect(details['versions']).toEqual([{ id: VERSION_ID, name: 'draft-v1', status: 'draft' }]);
    expect(requested).toEqual([`/api/v2/elitea_core/application/prompt_lib/${PUBLIC_PROJECT_ID}/${APP_ID}`]);
    expect(requested.some((path) => path.includes('/undefined'))).toBe(false);
  });

  it('falls back to /public_application/prompt_lib/{id} (without /undefined) on 403 for the public project', async () => {
    const requested: string[] = [];
    server.use(
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ error: 'forbidden' }, { status: 403 });
      }),
      http.get('*/elitea_core/public_application/prompt_lib/:applicationId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({
          id: APP_ID,
          name: 'Published Agent',
          version_details: { id: VERSION_ID, name: 'v1.0', status: 'published' },
        });
      }),
      http.get('*/elitea_core/public_application/prompt_lib/:applicationId/:versionName', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ error: 'wrong route' }, { status: 404 });
      }),
    );

    const queryClient = makeQueryClient();
    const { result } = renderHook(() => useFetchParticipantDetails(), { wrapper: createWrapper(queryClient) });
    await waitForPlatformSettings();

    const details = await result.current.fetchOriginalDetails(
      ChatParticipantType.Applications,
      APP_ID,
      PUBLIC_PROJECT_ID,
    );

    expect(details['name']).toBe('Published Agent');
    expect(requested).toEqual([
      `/api/v2/elitea_core/application/prompt_lib/${PUBLIC_PROJECT_ID}/${APP_ID}`,
      `/api/v2/elitea_core/public_application/prompt_lib/${APP_ID}`,
    ]);
    expect(requested.some((path) => path.includes('/undefined'))).toBe(false);
  });

  it('propagates 404 on the public project without falling back to /public_application/', async () => {
    const requested: string[] = [];
    server.use(
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ error: 'not found' }, { status: 404 });
      }),
      http.get('*/elitea_core/public_application/prompt_lib/*', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ id: APP_ID, name: 'Should Not Be Used' });
      }),
    );

    const queryClient = makeQueryClient();
    const { result } = renderHook(() => useFetchParticipantDetails(), { wrapper: createWrapper(queryClient) });
    await waitForPlatformSettings();

    await expect(
      result.current.fetchOriginalDetails(ChatParticipantType.Applications, APP_ID, PUBLIC_PROJECT_ID),
    ).rejects.toBeInstanceOf(EliteaApiError);
    expect(requested).toEqual([`/api/v2/elitea_core/application/prompt_lib/${PUBLIC_PROJECT_ID}/${APP_ID}`]);
  });

  it('propagates 403 on a non-public project without falling back to /public_application/', async () => {
    const requested: string[] = [];
    server.use(
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ error: 'forbidden' }, { status: 403 });
      }),
      http.get('*/elitea_core/public_application/prompt_lib/*', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ id: APP_ID, name: 'Should Not Be Used' });
      }),
    );

    const queryClient = makeQueryClient();
    const { result } = renderHook(() => useFetchParticipantDetails(), { wrapper: createWrapper(queryClient) });
    await waitForPlatformSettings();

    await expect(
      result.current.fetchOriginalDetails(ChatParticipantType.Applications, APP_ID, PRIVATE_PROJECT_ID),
    ).rejects.toBeInstanceOf(EliteaApiError);
    expect(requested).toEqual([`/api/v2/elitea_core/application/prompt_lib/${PRIVATE_PROJECT_ID}/${APP_ID}`]);
  });

  it('fetchOriginalVersionDetails reads a draft version for a public-project member', async () => {
    const requested: string[] = [];
    server.use(
      http.get('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ id: VERSION_ID, name: 'draft-v2', welcome_message: 'draft welcome' });
      }),
      http.get('*/elitea_core/public_application/prompt_lib/*', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({}, { status: 404 });
      }),
    );

    const queryClient = makeQueryClient();
    const { result } = renderHook(() => useFetchParticipantDetails(), { wrapper: createWrapper(queryClient) });
    await waitForPlatformSettings();

    const version = await result.current.fetchOriginalVersionDetails(
      ChatParticipantType.Applications,
      APP_ID,
      VERSION_ID,
      PUBLIC_PROJECT_ID,
      'draft-v2',
    );

    expect(version['welcome_message']).toBe('draft welcome');
    expect(requested).toEqual([`/api/v2/elitea_core/version/prompt_lib/${PUBLIC_PROJECT_ID}/${APP_ID}/${VERSION_ID}`]);
  });

  it('fetchOriginalVersionDetails falls back to the named public version on 403 when versionName is non-empty', async () => {
    const requested: string[] = [];
    server.use(
      http.get('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ error: 'forbidden' }, { status: 403 });
      }),
      http.get('*/elitea_core/public_application/prompt_lib/:applicationId/:versionName', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({
          id: APP_ID,
          version_details: { id: VERSION_ID, name: 'v2', welcome_message: 'named public welcome' },
        });
      }),
    );

    const queryClient = makeQueryClient();
    const { result } = renderHook(() => useFetchParticipantDetails(), { wrapper: createWrapper(queryClient) });
    await waitForPlatformSettings();

    const version = await result.current.fetchOriginalVersionDetails(
      ChatParticipantType.Applications,
      APP_ID,
      VERSION_ID,
      PUBLIC_PROJECT_ID,
      'v2',
    );

    expect(version['welcome_message']).toBe('named public welcome');
    expect(requested).toEqual([
      `/api/v2/elitea_core/version/prompt_lib/${PUBLIC_PROJECT_ID}/${APP_ID}/${VERSION_ID}`,
      `/api/v2/elitea_core/public_application/prompt_lib/${APP_ID}/v2`,
    ]);
  });

  it('fetchOriginalVersionDetails falls back to latest public version on 403 when versionName is empty', async () => {
    const requested: string[] = [];
    server.use(
      http.get('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({ error: 'forbidden' }, { status: 403 });
      }),
      http.get('*/elitea_core/public_application/prompt_lib/:applicationId', ({ request }) => {
        requested.push(new URL(request.url).pathname);
        return HttpResponse.json({
          id: APP_ID,
          version_details: { id: VERSION_ID, name: 'latest', welcome_message: 'latest public welcome' },
        });
      }),
    );

    const queryClient = makeQueryClient();
    const { result } = renderHook(() => useFetchParticipantDetails(), { wrapper: createWrapper(queryClient) });
    await waitForPlatformSettings();

    const version = await result.current.fetchOriginalVersionDetails(
      ChatParticipantType.Applications,
      APP_ID,
      VERSION_ID,
      PUBLIC_PROJECT_ID,
      '   ',
    );

    expect(version['welcome_message']).toBe('latest public welcome');
    expect(requested).toEqual([
      `/api/v2/elitea_core/version/prompt_lib/${PUBLIC_PROJECT_ID}/${APP_ID}/${VERSION_ID}`,
      `/api/v2/elitea_core/public_application/prompt_lib/${APP_ID}`,
    ]);
    expect(requested.some((path) => path.includes('/undefined'))).toBe(false);
  });

  it('propagates staleTime: 0 when forceRefetch is true', async () => {
    let fetches = 0;
    server.use(
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', () => {
        fetches += 1;
        return HttpResponse.json({ id: APP_ID, name: `Agent v${fetches}` });
      }),
    );

    const queryClient = new QueryClient({
      defaultOptions: {
        queries: {
          retry: false,
          staleTime: 60_000,
          gcTime: 60_000,
        },
      },
    });
    const { result } = renderHook(() => useFetchParticipantDetails(), { wrapper: createWrapper(queryClient) });

    const first = await result.current.fetchOriginalDetails(ChatParticipantType.Applications, APP_ID, PRIVATE_PROJECT_ID);
    const cached = await result.current.fetchOriginalDetails(ChatParticipantType.Applications, APP_ID, PRIVATE_PROJECT_ID);
    const refetched = await result.current.fetchOriginalDetails(ChatParticipantType.Applications, APP_ID, PRIVATE_PROJECT_ID, {
      forceRefetch: true,
    });

    expect(first['name']).toBe('Agent v1');
    expect(cached['name']).toBe('Agent v1');
    expect(refetched['name']).toBe('Agent v2');
    expect(fetches).toBe(2);
  });
});
