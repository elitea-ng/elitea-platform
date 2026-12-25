/**
 * The answer as it is written (issue 3975).
 *
 * The engine streams the model's text twice: down the token stream, which
 * the project event stream relays to the invoking user, and into the poll's
 * read-once `custom_events` as `llm_chunk` events. The hook shows the longer
 * copy while the question runs, never shows a fragment as a step, and keeps
 * the terminal document as the answer.
 *
 * Every test ends at a terminal state (issue 4001).
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { act, waitFor } from '@testing-library/react';

import type { InventoryTarget } from '@/entities/inventory';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { useSharedEventSource } from '@/shared/api/sse';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';

import { renderHookWithProviders } from '../__tests__/testUtils';
import { useInventoryAsk } from './useInventoryAsk';

const BASE = 'http://elitea.test/api/v2';
const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;
const TARGET: InventoryTarget = { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', settings: { bucket: 'graphs' } };
const ANSWER = 'CheckoutService places orders.';
const globals = globalThis as unknown as Record<string, unknown>;

let registry: TestEventSourceRegistry;

function chunk(text: string): { data: { message: string } } {
  return { data: { message: JSON.stringify({ event: 'llm_chunk', data: { text } }) } };
}

function frame(seq: number, text: string, id = 'inv-1'): string {
  return JSON.stringify({ invocation_id: id, seq, text });
}

function answered(): Record<string, unknown> {
  const data = JSON.stringify({ answer: ANSWER, citations: [], tool_calls: [], tokens_in: 1, tokens_out: 1 });
  return { status: 'Completed', result: JSON.stringify([{ object_type: 'message', result_target: 'response', data }]) };
}

/** Poll answers: each body once, in order, then InProgress until `settle`. */
function servePolls(...bodies: Record<string, unknown>[]): void {
  server.use(http.get(INVOCATION_ROUTE, () => HttpResponse.json({ status: 'InProgress' })));
  for (const body of [...bodies].reverse()) server.use(http.get(INVOCATION_ROUTE, () => HttpResponse.json(body), { once: true }));
}

async function settle(result: { readonly current: { readonly pendingQuestion: string | null } }): Promise<void> {
  server.use(http.get(INVOCATION_ROUTE, () => HttpResponse.json(answered())));
  await waitFor(() => {
    expect(result.current.pendingQuestion).toBeNull();
  });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  registry = installTestEventSource();
  globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public-1' };
  resetConfigForTests();
  server.use(http.post(INVOKE_ROUTE, () => HttpResponse.json({ invocation_id: 'inv-1', status: 'Started' })));
});

afterEach(() => {
  registry.restore();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
});

describe('useInventoryAsk: the answer as it is written', () => {
  it('grows the answer from the token stream while the run is in progress, then keeps the final document', async () => {
    servePolls();
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    expect(registry.getSources()[0]?.url).toBe('/api/v2/events/prompt_lib/00000007-0000-4000-8001-000000000000');
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBe('What places orders?');
    });
    act(() => {
      registry.emit('provider_token', frame(0, 'CheckoutService '));
      registry.emit('provider_token', frame(0, 'another run', 'inv-other'));
    });
    await waitFor(() => {
      expect(result.current.streamingAnswer).toBe('CheckoutService ');
    });
    act(() => {
      registry.emit('provider_token', frame(1, 'places orders'));
    });
    await waitFor(() => {
      expect(result.current.streamingAnswer).toBe('CheckoutService places orders');
    });

    await settle(result);
    expect(result.current.streamingAnswer).toBe('');
    expect(result.current.turns.map((turn) => turn.answer)).toEqual([ANSWER]);
    // The run ended: so did its subscription.
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(0);
    });
  });

  it('joins a project stream the page already holds open, and takes the frames published after the question (INV-012)', async () => {
    servePolls();
    // The sidebar's chat list opens the tab's one project-stream connection
    // at page load, long before a question is asked.
    const { result } = renderHookWithProviders(() => {
      useSharedEventSource('/api/v2/events/prompt_lib/00000007-0000-4000-8001-000000000000', 'sidebar', { conversation_activity: () => undefined });
      return useInventoryAsk(TARGET);
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBe('What places orders?');
    });
    // Still the one connection: the Ask panel joined it.
    expect(registry.getSources()).toHaveLength(1);
    act(() => {
      registry.emit('provider_token', frame(0, 'CheckoutService places orders.'));
    });
    await waitFor(() => {
      expect(result.current.streamingAnswer).toBe('CheckoutService places orders.');
    });
    await settle(result);
  });

  it('without a stream, grows the answer from the poll and never shows a fragment as a step', async () => {
    registry.restore();
    servePolls({ status: 'InProgress', custom_events: [{ data: { message: 'Searching the graph' } }, chunk('CheckoutService ')] }, {
      status: 'InProgress',
      custom_events: [chunk('places ')],
    });
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.streamingAnswer).toBe('CheckoutService places ');
    });
    expect(result.current.steps).toEqual(['Searching the graph']);
    await settle(result);
    expect(result.current.turns.map((turn) => turn.answer)).toEqual([ANSWER]);
  });

  it('falls back to the poll after a lost frame, with no text lost or shown twice', async () => {
    servePolls();
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    act(() => {
      registry.emit('provider_token', frame(0, 'CheckoutService '));
      // Frame 1 was lost: the stream is given up from here.
      registry.emit('provider_token', frame(2, 'orders.'));
    });
    await waitFor(() => {
      expect(result.current.streamingAnswer).toBe('CheckoutService ');
    });
    servePolls({ status: 'InProgress', custom_events: [chunk('CheckoutService '), chunk('places '), chunk('orders.')] });
    await waitFor(() => {
      expect(result.current.streamingAnswer).toBe('CheckoutService places orders.');
    });
    await settle(result);
  });

  it('Stop ends the stream: a frame after it adds nothing, and the run settles', async () => {
    servePolls();
    server.use(http.delete(INVOCATION_ROUTE, () => new HttpResponse(null, { status: 204 })));
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBe('What places orders?');
    });
    act(() => {
      registry.emit('provider_token', frame(0, 'CheckoutService '));
    });
    await waitFor(() => {
      expect(result.current.streamingAnswer).toBe('CheckoutService ');
    });
    act(() => {
      result.current.stop();
      registry.emit('provider_token', frame(1, 'places orders'));
    });
    expect(result.current.streamingAnswer).toBe('CheckoutService ');
    server.use(http.get(INVOCATION_ROUTE, () => HttpResponse.json({ status: 'Stopped' })));
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBeNull();
    });
    expect(result.current.streamingAnswer).toBe('');
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(0);
    });
  });
});
