/**
 * Asking the knowledge graph a question.
 *
 * `investigate` is declared on `inventory_search` and NOWHERE else. Sending it
 * to the `inventory` family is an unknown tool, refused as invalid input, which
 * reads on screen as a broken chat rather than as the wrong address — so the
 * family in the request path is asserted here.
 *
 * The other three guarantees are all about a wait the user cannot see into. The
 * agent streams what it is doing down `custom_events`, which are READ-ONCE, so
 * a run that stops draining them leaves a spinner. The answer arrives inside
 * the SPI envelope, so an unpeeled one is a wall of escaped JSON where the
 * answer belongs. And the CITATIONS are what make the answer checkable — losing
 * them leaves the reader nothing to verify it against.
 *
 * EVERY TEST ENDS AT A TERMINAL STATE, or after unmounting (issue 4001): a
 * test that ended mid-poll let the poll fire after teardown against a closed
 * client, the cause of a 1-in-4 flake. The hook itself sends nothing once
 * unmounted, and the unmount tests below hold that.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { act, waitFor } from '@testing-library/react';

import type { InventoryTarget } from '@/entities/inventory';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderHookWithProviders } from '../__tests__/testUtils';
import { useInventoryAsk } from './useInventoryAsk';

const BASE = 'http://elitea.test/api/v2';
const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;

const TARGET: InventoryTarget = { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', settings: { bucket: 'graphs' } };

interface Invoke {
  readonly path: string;
  readonly parameters: Record<string, unknown>;
}

function serveInvoke(): Invoke[] {
  const invokes: Invoke[] = [];
  server.use(
    http.post(INVOKE_ROUTE, async ({ request }) => {
      const body = (await request.json()) as { parameters: Record<string, unknown> };
      invokes.push({ path: new URL(request.url).pathname, parameters: body.parameters });
      return HttpResponse.json({ invocation_id: 'inv-1', status: 'Started' });
    }),
  );
  return invokes;
}

function servePoll(poll: Record<string, unknown>): void {
  server.use(http.get(INVOCATION_ROUTE, () => HttpResponse.json(poll)));
}

function envelope(data: string): string {
  return JSON.stringify([{ object_type: 'message', result_target: 'response', data }]);
}

function answered(document: unknown): Record<string, unknown> {
  return { status: 'Completed', result: envelope(JSON.stringify(document)) };
}

/**
 * The document `investigate` actually answers (services/elitea-inventory-engine
 * /src/investigate/mod.rs): `answer`, `citations`, `tool_calls` and the token
 * counts. There is no `entities` field — fixtures that invented one are how
 * the citation row shipped dead (#3969).
 */
const ANSWER = {
  answer: 'CheckoutService places orders through the order gateway.',
  citations: [
    { entity_name: 'CheckoutService' },
    { source_toolkit: 'code', file_path: 'src/checkout/service.py' },
    { entity_name: 'place_order' },
    // Repeats, empties and a file citation with no path: all dropped.
    { entity_name: 'CheckoutService' },
    { source_toolkit: 'code', file_path: 'src/checkout/service.py' },
    { entity_name: '' },
    { source_toolkit: 'code', file_path: null },
    'not-an-object',
  ],
  tool_calls: [{ tool: 'search_graph', args: { query: 'orders' }, result_preview: '…' }],
  tokens_in: 120,
  tokens_out: 40,
  total_tokens: 160,
};

/**
 * Let a running question reach a terminal state before the test ends (issue
 * 4001): a poll still ticking after the API client is reset fires against a
 * closed client. The engine answers, and the hook stops polling.
 */
async function settle(result: { readonly current: { readonly pendingQuestion: string | null } }): Promise<void> {
  servePoll(answered(ANSWER));
  await waitFor(() => {
    expect(result.current.pendingQuestion).toBeNull();
  });
}

/** Every request the mock server sees, counted from now. */
function countRequests(): { readonly count: () => number; readonly stop: () => void } {
  let count = 0;
  const listener = () => {
    count += 1;
  };
  server.events.on('request:start', listener);
  return {
    count: () => count,
    stop: () => {
      server.events.removeListener('request:start', listener);
    },
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('useInventoryAsk', () => {
  it('sends the question to investigate on the SEARCH family', async () => {
    const invokes = serveInvoke();
    servePoll({ status: 'InProgress' });

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('  What places orders?  ');
    });
    expect(result.current.pendingQuestion).toBe('What places orders?');

    await waitFor(() => {
      expect(invokes).toHaveLength(1);
    });
    expect(invokes[0]?.path).toBe('/api/v2/inventory/tools/00000007-0000-4000-8001-000000000000/inventory_search/investigate/invoke');
    expect(invokes[0]?.parameters).toEqual({
      question: 'What places orders?',
      output_format: 'json',
    });
    await settle(result);
  });

  it('records the answer and the citations it came from', async () => {
    serveInvoke();
    servePoll(answered(ANSWER));

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });

    await waitFor(() => {
      expect(result.current.turns).toHaveLength(1);
    });
    expect(result.current.turns[0]).toEqual({
      question: 'What places orders?',
      answer: 'CheckoutService places orders through the order gateway.',
      // Duplicates and empties dropped: a citation the reader cannot open is
      // not a citation. The engine's order is kept.
      citations: [
        { kind: 'entity', name: 'CheckoutService' },
        { kind: 'file', source: 'code', path: 'src/checkout/service.py' },
        { kind: 'entity', name: 'place_order' },
      ],
    });
    expect(result.current.pendingQuestion).toBeNull();
    // The answer is NEW: the one signal the canvas merges on (issue 3972 review).
    expect(result.current.answered).toBe(result.current.turns[0]);
  });

  it('marks no answer as new when a stored conversation is resumed', () => {
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.resume([{ question: 'q', answer: 'a', citations: [] }], 'stored-key');
    });
    expect(result.current.turns).toHaveLength(1);
    expect(result.current.answered).toBeNull();
  });

  it('falls back to the peeled text when the engine answered no document', async () => {
    // A provider answering prose still answered. An empty bubble here reports a
    // working engine as broken.
    serveInvoke();
    servePoll({ status: 'Completed', result: envelope('The graph holds no order flow.') });

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.turns[0]?.answer).toBe('The graph holds no order flow.');
    });
    expect(result.current.turns[0]?.citations).toEqual([]);
  });

  it('reads no citations out of an `entities` field the engine never sends', async () => {
    // The shape this hook used to read. A document carrying it and no
    // `citations` must cite nothing, so the old fixture cannot pass again.
    serveInvoke();
    servePoll(answered({ answer: 'CheckoutService.', entities: ['code:checkout-service'] }));

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.turns).toHaveLength(1);
    });
    expect(result.current.turns[0]?.citations).toEqual([]);
  });

  it('shows what the agent said it was doing', async () => {
    serveInvoke();
    servePoll({
      ...answered(ANSWER),
      custom_events: [
        { data: { message: 'Searching the graph' } },
        { data: { message: { text: 'Following relations' } } },
        { data: { message: { unreadable: true } } },
      ],
    });

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.steps).toEqual(['Searching the graph', 'Following relations']);
    });
  });

  it('PEELS a refusal, so the banner shows a sentence and not the envelope', async () => {
    serveInvoke();
    servePoll({
      status: 'Error',
      result: envelope('This inventory has no graph to investigate.'),
      error_category: 'resource_not_found',
    });

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.error).toBe('This inventory has no graph to investigate.');
    });
    expect(result.current.turns).toEqual([]);
    expect(result.current.pendingQuestion).toBeNull();
  });

  it('reports a question that could not be started', async () => {
    server.use(http.post(INVOKE_ROUTE, () => HttpResponse.json({ status: 'Started' })));
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.error).toMatch(/returned no invocation/);
    });
    expect(result.current.pendingQuestion).toBeNull();
  });

  it('refuses an empty question', () => {
    const invokes = serveInvoke();
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('   ');
    });
    expect(result.current.pendingQuestion).toBeNull();
    expect(invokes).toEqual([]);
  });

  it('refuses a second question while one is running', async () => {
    // Two runs interleave their events on a screen that shows one transcript.
    const invokes = serveInvoke();
    servePoll({ status: 'InProgress' });

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('first');
    });
    await waitFor(() => {
      expect(invokes).toHaveLength(1);
    });

    act(() => {
      result.current.ask('second');
    });
    expect(result.current.pendingQuestion).toBe('first');
    expect(invokes).toHaveLength(1);
    await settle(result);
  });

  it('cancels the run the user stopped, addressing the search family', async () => {
    serveInvoke();
    servePoll({ status: 'InProgress' });
    const cancels: string[] = [];
    server.use(
      http.delete(INVOCATION_ROUTE, ({ request }) => {
        cancels.push(new URL(request.url).pathname);
        return new HttpResponse(null, { status: 204 });
      }),
    );

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBe('What places orders?');
    });

    act(() => {
      result.current.stop();
    });
    await waitFor(() => {
      expect(cancels).toEqual(['/api/v2/inventory/invocations/00000007-0000-4000-8001-000000000000/inventory_search/investigate/inv-1']);
    });
    // The engine reports the run stopped; the test ends on that, not mid-poll.
    servePoll({ status: 'Stopped' });
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBeNull();
    });
  });

  it('cancels the run as soon as it has a name when Stop was pressed while the invoke was in flight', async () => {
    let release: () => void = () => undefined;
    const invoked = new Promise<void>((resolve) => {
      release = resolve;
    });
    server.use(
      http.post(INVOKE_ROUTE, async () => {
        await invoked;
        return HttpResponse.json({ invocation_id: 'inv-1', status: 'Started' });
      }),
    );
    const cancels: string[] = [];
    server.use(
      http.get(INVOCATION_ROUTE, () => HttpResponse.json({ status: 'Stopped' })),
      http.delete(INVOCATION_ROUTE, ({ request }) => {
        cancels.push(new URL(request.url).pathname);
        return new HttpResponse(null, { status: 204 });
      }),
    );

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    act(() => {
      result.current.ask('What places orders?');
    });
    act(() => {
      result.current.stop();
    });
    expect(cancels).toEqual([]);
    release();
    await waitFor(() => {
      expect(cancels).toEqual(['/api/v2/inventory/invocations/00000007-0000-4000-8001-000000000000/inventory_search/investigate/inv-1']);
    });
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBeNull();
    });
  });

  it('does nothing when stop is pressed with no question in flight', () => {
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    expect(() => {
      result.current.stop();
    }).not.toThrow();
  });

  it('clears the transcript without cancelling the run', async () => {
    // Clearing is a VIEW action. Stopping an invocation the user did not ask to
    // stop would lose an answer they are still waiting for.
    serveInvoke();
    servePoll(answered(ANSWER));
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));

    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.turns).toHaveLength(1);
    });

    act(() => {
      result.current.clear();
    });
    expect(result.current.turns).toEqual([]);
    expect(result.current.error).toBeNull();
  });

  it('saves every question under the session key, and Clear starts a new session', async () => {
    // Issue 3973: the facade files the question under X-Elitea-Inventory-Chat.
    const headers: Headers[] = [];
    server.use(
      http.post(INVOKE_ROUTE, ({ request }) => {
        headers.push(request.headers);
        return HttpResponse.json({ invocation_id: `inv-${String(headers.length)}`, status: 'Started' });
      }),
    );
    servePoll(answered(ANSWER));

    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    const first = result.current.chatKey;
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.turns).toHaveLength(1);
    });
    expect(headers[0]?.get('X-Elitea-Inventory-Chat')).toBe(first);
    expect(headers[0]?.get('X-Elitea-Inventory-Toolkit')).toBe('00000042-0000-4000-8001-000000000000');

    act(() => {
      result.current.clear();
    });
    expect(result.current.turns).toEqual([]);
    expect(result.current.chatKey).not.toBe(first);
    const second = result.current.chatKey;
    act(() => {
      result.current.ask('And who pays?');
    });
    await waitFor(() => {
      expect(headers).toHaveLength(2);
    });
    expect(headers[1]?.get('X-Elitea-Inventory-Chat')).toBe(second);
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBeNull();
    });
  });

  it('refuses to switch sessions while a question is running', async () => {
    serveInvoke();
    let polls = 0;
    server.use(
      http.get(INVOCATION_ROUTE, () => {
        polls += 1;
        return HttpResponse.json({ status: 'InProgress' });
      }),
    );
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
    const key = result.current.chatKey;
    act(() => {
      result.current.ask('What places orders?');
    });
    // Before the invoke has even answered, and after.
    act(() => {
      result.current.clear();
      result.current.resume([{ question: 'q', answer: 'a', citations: [] }], 'other-key');
    });
    expect(result.current.chatKey).toBe(key);
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBe('What places orders?');
    });
    act(() => {
      result.current.clear();
    });
    expect(result.current.chatKey).toBe(key);

    // Let the run settle before the test ends: a poll still ticking after the
    // client is reset rejects unhandled and fails the file.
    await waitFor(() => {
      expect(polls).toBeGreaterThan(0);
    });
    servePoll(answered(ANSWER));
    await waitFor(() => {
      expect(result.current.pendingQuestion).toBeNull();
    });
    expect(result.current.turns).toHaveLength(1);
  });

  it('mints the session key without randomUUID, which a plain-http page lacks', () => {
    const original = Object.getOwnPropertyDescriptor(crypto, 'randomUUID');
    Object.defineProperty(crypto, 'randomUUID', { value: undefined, configurable: true });
    try {
      const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
      expect(result.current.chatKey).toMatch(/^[0-9a-f]{32}$/);
    } finally {
      if (original === undefined) {
        Reflect.deleteProperty(crypto, 'randomUUID');
      } else {
        Object.defineProperty(crypto, 'randomUUID', original);
      }
    }
  });

  describe('resolveEntity', () => {
    it('resolves a cited name to the id of the entity get_entity answers', async () => {
      const invokes = serveInvoke();
      servePoll(answered({ entity: { id: 'code:checkout-service', name: 'CheckoutService' } }));

      const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
      await expect(result.current.resolveEntity('CheckoutService')).resolves.toBe('code:checkout-service');
      expect(invokes[0]?.path).toBe('/api/v2/inventory/tools/00000007-0000-4000-8001-000000000000/inventory/get_entity/invoke');
      expect(invokes[0]?.parameters).toMatchObject({ entity_name: 'CheckoutService' });
    });

    it('answers null when get_entity answers no entity', async () => {
      serveInvoke();
      servePoll(answered({ count: 0 }));

      const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
      await expect(result.current.resolveEntity('CheckoutService')).resolves.toBeNull();
    });

    it('answers null for a cited name the graph does not hold', async () => {
      // The engine cites every backticked span, `npm install` included.
      serveInvoke();
      servePoll({
        status: 'Error',
        result: envelope("Entity 'npm install' not found"),
        error_category: 'resource_not_found',
      });

      const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET));
      await expect(result.current.resolveEntity('npm install')).resolves.toBeNull();
    });
  });

  describe('after unmount (issue 4001)', () => {
    it('sends no further poll once the screen is gone', async () => {
      serveInvoke();
      let polls = 0;
      server.use(
        http.get(INVOCATION_ROUTE, () => {
          polls += 1;
          return HttpResponse.json({ status: 'InProgress' });
        }),
      );
      const { result, unmount } = renderHookWithProviders(() => useInventoryAsk(TARGET));
      act(() => {
        result.current.ask('What places orders?');
      });
      await waitFor(() => {
        expect(polls).toBeGreaterThan(0);
      });
      const requests = countRequests();
      unmount();
      // Longer than one poll interval (1 s): a live timer would have fired.
      await new Promise((resolve) => setTimeout(resolve, 1500));
      requests.stop();
      expect(requests.count()).toBe(0);
    });

    it('sends nothing when the invoke answers after unmount, even with Stop pressed', async () => {
      // Fails on the hook before issue 4001: the late invoke answer sent the
      // pending Stop as a DELETE, after the screen had gone.
      let release: () => void = () => undefined;
      const invoked = new Promise<void>((resolve) => {
        release = resolve;
      });
      let answered = false;
      server.use(
        http.post(INVOKE_ROUTE, async () => {
          await invoked;
          answered = true;
          return HttpResponse.json({ invocation_id: 'inv-1', status: 'Started' });
        }),
        http.get(INVOCATION_ROUTE, () => HttpResponse.json({ status: 'InProgress' })),
        http.delete(INVOCATION_ROUTE, () => new HttpResponse(null, { status: 204 })),
      );
      const { result, unmount } = renderHookWithProviders(() => useInventoryAsk(TARGET));
      act(() => {
        result.current.ask('What places orders?');
      });
      act(() => {
        result.current.stop();
      });
      const requests = countRequests();
      unmount();
      release();
      await waitFor(() => {
        expect(answered).toBe(true);
      });
      // Let the answered invoke's handlers run; any request they made would be counted.
      await new Promise((resolve) => setTimeout(resolve, 50));
      requests.stop();
      expect(requests.count()).toBe(0);
    });
  });
});
