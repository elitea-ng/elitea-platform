import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useToolkitTools } from './toolkitToolsApi';

const AVAILABLE_TOOLS_URL = '/api/v2/elitea_core/toolkit_available_tools/prompt_lib/proj-1/tk-1';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

function renderTools() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { readonly children: ReactNode }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
  return renderHook(() => useToolkitTools({ projectId: 'proj-1', toolkitId: 'tk-1' }), { wrapper });
}

describe('useToolkitTools discovery-off classification', () => {
  it('reports the fixed 503 body as discovery turned off', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ error: 'toolkit discovery unavailable' }, { status: 503 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.isDiscoveryDisabled).toBe(true);
  });

  it('keeps a 503 with another body as an ordinary failure', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ error: 'toolkit settings could not be resolved' }, { status: 503 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.isDiscoveryDisabled).toBe(false);
  });

  it('keeps a 500 with the discovery body as an ordinary failure', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ error: 'toolkit discovery unavailable' }, { status: 500 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.isDiscoveryDisabled).toBe(false);
  });

  it('keeps a 503 with no JSON body as an ordinary failure', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => new HttpResponse('Service Unavailable', { status: 503 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.isDiscoveryDisabled).toBe(false);
  });

  it('is not set after a successful read', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ tools: [{ id: '1', name: 'alpha', type: 'github' }], total: 1 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.toolNames).toEqual(['alpha']));
    expect(result.current.isError).toBe(false);
    expect(result.current.isDiscoveryDisabled).toBe(false);
  });
});

// Issue 3954: a read the server refused for a stated reason says what to fix,
// in the client's own (translated) words, with the support reference.
describe('useToolkitTools discovery failure', () => {
  it('names a known reason in the client\'s words, with the support reference, and offers a retry', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ ok: false, reason: 'discovery_failed', error: 'server words', support_ref: 'sr-0123456789abcdef' }, { status: 503 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.failure?.message).toMatch(/^The tools could not be listed: the toolkit's server/);
    expect(result.current.failure?.message).toContain('Support reference: sr-0123456789abcdef');
    expect(result.current.failure?.retryable).toBe(true);
    expect(result.current.isDiscoveryDisabled).toBe(false);
  });

  it('offers no retry where the saved settings must change first', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ ok: false, reason: 'mcp_url_missing', error: 'x' }, { status: 422 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.failure).toEqual({ message: 'This MCP has no server URL. Add the URL in the configuration and save.', retryable: false });
  });

  it('names a cause in the server sentence and offers a retry only where a retry can help', async () => {
    for (const [reason, retryable] of [
      ['toolkit.mcp_host_unreachable', false],
      ['toolkit.mcp_tls_untrusted', false],
      ['toolkit.mcp_timeout', true],
    ] as const) {
      server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ ok: false, reason, error: 'The cause sentence.' }, { status: 503 })));

      const { result } = renderTools();

      await waitFor(() => expect(result.current.isError).toBe(true));
      expect(result.current.failure).toEqual({ message: 'The cause sentence.', retryable });
    }
  });

  it('falls back to the server sentence for a reason it does not know', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ ok: false, reason: 'something_new', error: 'The server says why.' }, { status: 422 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.failure).toEqual({ message: 'The server says why.', retryable: true });
  });

  it('carries no failure for a server fault, which names no reason', async () => {
    server.use(http.get(AVAILABLE_TOOLS_URL, () => HttpResponse.json({ ok: false, error: 'Something went wrong.', support_ref: 'sr-1' }, { status: 500 })));

    const { result } = renderTools();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.failure).toBeUndefined();
  });
});
