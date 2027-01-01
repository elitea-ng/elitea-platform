import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { RuntimeCapabilities } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { hiddenToolkitTypes, isChatDiscoveryAvailable, isInternalToolAvailable, useRuntimeCapabilities } from './runtimeCapabilities';

const RUST: RuntimeCapabilities = {
  worker: 'rust',
  internal_tools: {
    image_generation: false,
    data_analysis: true,
    internal_mcp: false,
    swarm: false,
    // Served natively by the Rust worker (planner and
    // attachments port), so not marked unavailable there.
    planner: true,
    attachments: true,
    subagents: true,
  },
  hidden_toolkit_types: ['jira', 'confluence', 'testio'],
};

describe('isChatDiscoveryAvailable', () => {
  it('offers Auto-discovery until the server says otherwise, for every reason it gives', () => {
    expect(isChatDiscoveryAvailable(undefined)).toBe(true);
    expect(isChatDiscoveryAvailable(RUST)).toBe(true);
    expect(isChatDiscoveryAvailable({ ...RUST, chat_discovery: { available: true } })).toBe(true);
    for (const reason of ['platform_forbidden', 'project_off', 'nothing_to_find'] as const) {
      expect(isChatDiscoveryAvailable({ ...RUST, chat_discovery: { available: false, reason } })).toBe(false);
    }
  });
});

describe('isInternalToolAvailable', () => {
  it('reports false for a tool the Rust worker still skips on a Rust deployment (#866)', () => {
    expect(isInternalToolAvailable(RUST, 'swarm')).toBe(false);
    expect(isInternalToolAvailable(RUST, 'image_generation')).toBe(false);
  });

  it('reports true on a Rust deployment for the tools it serves natively', () => {
    expect(isInternalToolAvailable(RUST, 'planner')).toBe(true);
    expect(isInternalToolAvailable(RUST, 'attachments')).toBe(true);
    expect(isInternalToolAvailable(RUST, 'data_analysis')).toBe(true);
    expect(isInternalToolAvailable(RUST, 'subagents')).toBe(true);
  });

  // A name absent from internal_tools must not read as unavailable just
  // because it is absent.
  it('defaults to available for a tool name the capabilities response does not mention', () => {
    expect(isInternalToolAvailable(RUST, 'a_tool_this_endpoint_has_not_been_taught')).toBe(true);
  });

  it('defaults to available while the query has not resolved', () => {
    expect(isInternalToolAvailable(undefined, 'planner')).toBe(true);
  });
});

describe('hiddenToolkitTypes', () => {
  it('returns the configured worker set as-is (#865)', () => {
    const hidden = hiddenToolkitTypes(RUST);
    expect(hidden.has('jira')).toBe(true);
    expect(hidden.has('confluence')).toBe(true);
    expect(hidden.has('sql')).toBe(false);
  });

  it('is empty while the query has not resolved — never withholds a type on missing data', () => {
    expect(hiddenToolkitTypes(undefined).size).toBe(0);
  });
});

// Issue 4233 (client contract 1.147): the answer is asked about a project, so an image model that only the
// project holds turns image generation on for that project.
describe('useRuntimeCapabilities with a project', () => {
  const P7 = '00000007-0000-4000-8001-000000000000';
  const PATH = '/api/v2/elitea_core/runtime_capabilities';
  const asked: (string | null)[] = [];

  beforeEach(() => {
    asked.length = 0;
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(
      http.get(PATH, ({ request }) => {
        const project = new URL(request.url).searchParams.get('project_id');
        asked.push(project);
        return HttpResponse.json({
          worker: 'rust',
          internal_tools: { image_generation: project === P7 },
          hidden_toolkit_types: [],
        });
      }),
    );
  });
  afterEach(() => {
    resetGeneratedClient();
  });

  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{children}</QueryClientProvider>
  );

  it('sends the project, and answers for it', async () => {
    const { result } = renderHook(() => useRuntimeCapabilities(P7), { wrapper });
    await waitFor(() => expect(result.current?.internal_tools?.['image_generation']).toBe(true));
    expect(asked).toEqual([P7]);
  });

  it('sends no project when there is none or it is not a GUID (an old number included)', async () => {
    for (const project of [undefined, '', 'abc', '0', '-2', '1.5', '7']) {
      asked.length = 0;
      const { result, unmount } = renderHook(() => useRuntimeCapabilities(project), { wrapper });
      await waitFor(() => expect(result.current).toBeDefined());
      expect(asked, String(project)).toEqual([null]);
      unmount();
    }
  });

  it('falls back to the deployment answer when the project refuses the question', async () => {
    server.use(
      http.get(PATH, ({ request }) =>
        new URL(request.url).searchParams.has('project_id')
          ? new HttpResponse(null, { status: 403 })
          : HttpResponse.json({ worker: 'rust', internal_tools: { planner: true }, hidden_toolkit_types: [] }),
      ),
    );
    const { result } = renderHook(() => useRuntimeCapabilities(P7), { wrapper });
    await waitFor(() => expect(result.current?.internal_tools?.['planner']).toBe(true));
  });
});
