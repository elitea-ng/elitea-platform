/**
 * The DeepWiki chat panel follows its answers as they are written (issue
 * 3975): it hands the wiki's project to the chat controller, which then joins
 * that project's event stream while a turn runs. Without the project the
 * chat silently falls back to the poll, which a reader cannot tell apart.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';

import type { WikiChatTarget } from '../api/wikiChatApi';
import { WHOLE_WIKI } from './chatScope';
import { useWikiChatPanel } from './useWikiChatPanel';

const BASE = 'http://elitea.test/api/v2';
const TARGET: WikiChatTarget = {
  projectId: '00000007-0000-4000-8001-000000000000',
  toolkitId: '00000042-0000-4000-8001-000000000000',
  toolkitName: 'wiki',
  toolkitType: 'deepwiki',
  settings: { toolkit_configuration_llm_model: 'gpt-5' },
};
const globals = globalThis as unknown as Record<string, unknown>;
let registry: TestEventSourceRegistry;
let ids = 0;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  registry = installTestEventSource();
  globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public-1' };
  resetConfigForTests();
  server.use(
    http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, () => HttpResponse.json({ invocation_id: 'inv-1' })),
    http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () => HttpResponse.json({ status: 'InProgress' })),
    http.get(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, () => HttpResponse.json({ total: 0, rows: [] })),
  );
});

afterEach(() => {
  registry.restore();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
});

function wrapper({ children }: { readonly children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

describe('useWikiChatPanel: the answer as it is written', () => {
  it('follows the wiki project\'s event stream while a question runs, and shows its frames', async () => {
    const { result } = renderHook(
      () => useWikiChatPanel({ open: false, target: TARGET, scope: WHOLE_WIKI, llmModel: '', newId: () => `id-${String((ids += 1))}` }),
      { wrapper },
    );
    act(() => {
      result.current.chat.send('Where is the router?');
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    expect(registry.getSources()[0]?.url).toBe('/api/v2/events/prompt_lib/00000007-0000-4000-8001-000000000000');
    await waitFor(() => {
      expect(result.current.chat.state.isLoading).toBe(true);
    });
    act(() => {
      registry.emit('provider_token', JSON.stringify({ invocation_id: 'inv-1', seq: 0, text: 'The router is ' }));
    });
    await waitFor(() => {
      expect(result.current.chat.state.streamingText).toBe('The router is ');
    });
    server.use(http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () => HttpResponse.json({ status: 'Completed', result: 'The router is in api.' })));
    await waitFor(() => {
      expect(result.current.chat.state.isLoading).toBe(false);
    });
  });
});
