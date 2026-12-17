/**
 * Journey INV-012 (issue 3975): the Ask answer grows as it is written, the
 * final document replaces it, Stop ends the stream and the run, and a lost
 * stream falls back to the poll.
 *
 * ## A stubbed streaming provider
 *
 * The workspace, the drawer and the browser's whole client are the real
 * stack's. What is stubbed is the PROVIDER's side of one question: the
 * `investigate` invoke, its poll and its cancel, and the project event
 * stream that carries the token frames elitea-main relays
 * (providerhost/tokenstream). The stack's Inventory fixture runner answers at
 * once and writes no fragments, so it cannot show an answer mid-way; the
 * stub holds the run open for as long as the test needs, which is what makes
 * "growing while in progress" an assertion rather than a race.
 *
 * The frames are the wire shape the server writes: `provider_token`
 * `{invocation_id, seq, text}` and `provider_token_end`. The poll's copy of
 * the same fragments is the read-once `llm_chunk` events.
 *
 * THE STREAM IS LIVE, AND SHARED. The project event stream is one connection
 * per tab, opened at page load by the sidebar's chat list long before a
 * question is asked; the Ask panel joins it. A stubbed response that carried
 * the frames from the start would hand them to that first connection, before
 * any run exists, and they would be dropped as another run's. So the stub does
 * what the relay does: a run's frames are PUBLISHED when its invoke is
 * accepted, and the next connection delivers them once. A short `retry`
 * keeps the browser reconnecting, which is how a fulfilled (ended) response
 * stands in for a stream that stays open.
 */
import { expect, test, type Page, type Route } from '@playwright/test';

import { STORAGE_STATE } from '../../../playwright.config';
import { openReadOnlyWorkspace } from './helpers';

const INVOKE = /\/api\/v2\/inventory\/tools\/[^/]+\/inventory_search\/investigate\/invoke$/;
const INVOCATION = /\/api\/v2\/inventory\/invocations\/[^/]+\/inventory_search\/investigate\/(invocation_e2e_[a-z]+)$/;
const PROJECT_STREAM = /\/api\/v2\/events\/prompt_lib\/[^/?]+$/;

const STREAMED = ['**CheckoutService** places ', 'orders through ', 'the order gateway.'];
const FINAL = 'CheckoutService places orders through the order gateway, then confirms them.';

/** One SSE frame, as the project event stream writes it. */
function sse(event: string, data: Record<string, unknown>): string {
  return `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
}

/** One run's token frames, as the relay publishes them; no end yet. */
function tokenFrames(invocationId: string, fragments: readonly string[]): string {
  return fragments.map((text, seq) => sse('provider_token', { invocation_id: invocationId, seq, text })).join('');
}

/** How soon the browser reconnects to the stubbed (ended) stream. */
const RECONNECT = 'retry: 200\n\n';

function completed(answer: string): Record<string, unknown> {
  const data = JSON.stringify({ answer, citations: [], tool_calls: [], tokens_in: 30, tokens_out: 12, total_tokens: 42 });
  return { status: 'Completed', result: JSON.stringify([{ object_type: 'message', result_target: 'response', data }]) };
}

const chunk = (text: string) => ({ data: { message: JSON.stringify({ event: 'llm_chunk', data: { text } }) } });

interface Provider {
  /** What the next poll of `id` answers (then InProgress until changed). */
  answer(id: string, body: Record<string, unknown>): void;
  readonly cancelled: string[];
}

/**
 * Stub the provider side of each question: invoke names the next id in `ids`
 * and hands that run's fragments to `publish`, as the relay does once the
 * provider accepts.
 */
async function stubProvider(page: Page, ids: string[], publish: (id: string) => void): Promise<Provider> {
  const next = new Map<string, Record<string, unknown>>();
  const cancelled: string[] = [];
  await page.route(INVOKE, (route) => {
    const id = ids.shift() ?? 'invocation_e2e_extra';
    publish(id);
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ invocation_id: id, status: 'Started' }) });
  });
  await page.route(INVOCATION, (route: Route) => {
    const id = INVOCATION.exec(new URL(route.request().url()).pathname)?.[1] ?? '';
    if (route.request().method() === 'DELETE') {
      cancelled.push(id);
      next.set(id, { status: 'Error', result: JSON.stringify([{ object_type: 'message', result_target: 'response', data: 'Invocation cancelled' }]), error: 'Invocation cancelled' });
      return route.fulfill({ status: 204 });
    }
    const body = next.get(id) ?? { invocation_id: id, status: 'InProgress' };
    if (body['status'] === 'InProgress') next.delete(id);
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  });
  return { answer: (id, body) => next.set(id, body), cancelled };
}

async function ask(page: Page, question: string): Promise<void> {
  await page.getByTestId('inventory-ask-input').fill(question);
  await page.getByTestId('inventory-ask-send').click();
  await expect(page.getByTestId('inventory-ask-stop')).toBeVisible();
}

test.describe('Inventory ask: the answer as it is written', () => {
  test.use({ storageState: STORAGE_STATE.member });
  test.describe.configure({ timeout: 120_000 });

  test('INV-012: the answer streams, the document replaces it, Stop ends it, and the poll covers a lost stream', async ({ page }) => {
    const fragments: Record<string, readonly string[]> = {
      invocation_e2e_streamed: STREAMED,
      invocation_e2e_stopped: ['A partial '],
    };
    // Frames published and not yet delivered: the next connection takes them.
    let published = '';
    let streamStatus = 200;
    const provider = await stubProvider(page, ['invocation_e2e_streamed', 'invocation_e2e_stopped', 'invocation_e2e_polled'], (id) => {
      published += tokenFrames(id, fragments[id] ?? []);
    });
    await page.route(PROJECT_STREAM, (route) => {
      const body = streamStatus === 200 ? RECONNECT + published : '';
      if (streamStatus === 200) published = '';
      return route.fulfill({ status: streamStatus, contentType: 'text/event-stream', body });
    });

    await openReadOnlyWorkspace(page);
    await page.getByTestId('inventory-open-ask').click();
    await expect(page.getByTestId('inventory-ask-panel')).toBeVisible({ timeout: 30_000 });

    // 1. The answer grows while the run is still going, rendered as Markdown.
    await ask(page, 'What places orders?');
    const streaming = page.getByTestId('inventory-ask-streaming');
    await expect(streaming).toContainText('CheckoutService places orders through the order gateway.');
    await expect(streaming.locator('strong')).toHaveText('CheckoutService');
    await expect(page.getByTestId('inventory-ask-stop')).toBeVisible();
    // The poll's copy of the same fragments adds nothing twice.
    provider.answer('invocation_e2e_streamed', { status: 'InProgress', custom_events: STREAMED.map(chunk) });
    // Two polls: the one that drained those events, and one after it.
    for (let i = 0; i < 2; i += 1) {
      await page.waitForResponse((response) => INVOCATION.test(new URL(response.url()).pathname) && response.request().method() === 'GET');
    }
    await expect(streaming).toHaveText(/^CheckoutService places orders through the order gateway\.$/);

    // The run lands: the final document replaces the streamed text.
    provider.answer('invocation_e2e_streamed', completed(FINAL));
    await expect(page.getByTestId('inventory-ask-answer').last()).toContainText(FINAL);
    await expect(streaming).toHaveCount(0);

    // 2. Stop ends the stream and the run.
    await ask(page, 'And payments?');
    await expect(streaming).toContainText('A partial');
    await page.getByTestId('inventory-ask-stop').click();
    await expect.poll(() => provider.cancelled).toEqual(['invocation_e2e_stopped']);
    await expect(page.getByTestId('inventory-ask-running')).toHaveCount(0);
    await expect(streaming).toHaveCount(0);
    await expect(page.getByTestId('inventory-ask-send')).toBeVisible();

    // 3. No stream at all: the poll's fragments grow the answer, never as steps.
    streamStatus = 503;
    await ask(page, 'Where are refunds?');
    provider.answer('invocation_e2e_polled', { status: 'InProgress', custom_events: [{ data: { message: 'Searching the graph' } }, chunk('Refunds live ')] });
    await expect(streaming).toContainText('Refunds live');
    await expect(page.getByTestId('inventory-ask-steps')).toHaveText('Searching the graph');
    provider.answer('invocation_e2e_polled', { status: 'InProgress', custom_events: [chunk('in billing.')] });
    await expect(streaming).toContainText('Refunds live in billing.');
    provider.answer('invocation_e2e_polled', completed('Refunds live in billing.'));
    await expect(page.getByTestId('inventory-ask-answer').last()).toContainText('Refunds live in billing.');
    await expect(streaming).toHaveCount(0);
  });
});
