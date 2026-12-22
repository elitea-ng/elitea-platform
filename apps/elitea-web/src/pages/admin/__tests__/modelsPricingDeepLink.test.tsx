/**
 * The address of Models and pricing has two writers: the list keeps its search,
 * filters and page there (issue 4198), and the command palette opens the page
 * with a search (`?q=`, issue 4202). These run the real admin router, on the
 * real address, with the real palette.
 */
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { mountAdmin, setUpAccess, tearDownAccess } from './accessHarness';

const T = testTimeout(30_000);
const TOTAL = 130;

let asked: URLSearchParams[] = [];

/** The requests of the page; the palette asks the same route with its own small limit. */
const pageRequests = (): URLSearchParams[] => asked.filter((params) => params.has('offset') && params.get('limit') === '50');

beforeEach(() => {
  setUpAccess();
  asked = [];
  server.use(
    http.get('*/admin/gateway/models', ({ request }) => {
      const params = new URL(request.url).searchParams;
      asked.push(params);
      const offset = Number(params.get('offset') ?? 0);
      const limit = Number(params.get('limit') ?? 50);
      const items = Array.from({ length: Math.max(0, Math.min(limit, TOTAL - offset)) }, (_, index) => ({
        id: `id-${String(offset + index)}`, provider: 'openai', model_name: `gpt-${String(offset + index)}`,
        input_cost_per_1m_tokens: 1, output_cost_per_1m_tokens: 2, input_cost_per_1m_seconds: null, output_cost_per_1m_seconds: null,
        input_cost_per_1m_characters: null, output_cost_per_1m_characters: null, price_overridden: false,
        requests: 0, total_tokens: 0, cost_usd: 0,
      }));
      return HttpResponse.json({ window: '24h', items, unpriced: [], total: TOTAL, limit, offset, truncated: false, providers: ['openai', 'zeta'] });
    }),
    http.get('*/admin/auth_users/administration', () => HttpResponse.json({ rows: [], total: 0, counts: { platform: 0, system: 0 } })),
    http.get('*/admin/projects/administration', () => HttpResponse.json({ rows: [], total: 0, counts: { team: 0, personal: 0 } })),
    http.get('*/admin/plugin_config_schemas/administration', () => HttpResponse.json({ sections: [] })),
    http.get('*/admin/toolkit_types/administration', () => HttpResponse.json({ types: [], rows: [], total: 0 })),
    http.get('*/admin/access/tokens', () => HttpResponse.json({ rows: [], total: 0 })),
  );
});

afterEach(() => {
  tearDownAccess();
  window.localStorage.clear();
  window.history.replaceState(null, '', '/');
});

/** Types `term` in the palette and opens its first model. */
async function openModelFromPalette(term: string): Promise<void> {
  fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
  await userEvent.type(await screen.findByTestId('admin-palette-input'), term);
  const models = await screen.findByTestId('admin-palette-group-models');
  await userEvent.click(within(models).getAllByRole('button')[0]!);
}

describe('Models and pricing and the command palette', () => {
  it('a reload keeps the page beside the search', async () => {
    await mountAdmin('/models/pricing?q=gpt&offset=50');

    await waitFor(() => expect(screen.getByTestId('llm-proxy-models-pager')).toHaveTextContent('51–100 of 130'));
    expect(screen.getByTestId('llm-proxy-search')).toHaveValue('gpt');
    expect(pageRequests().every((params) => params.get('offset') === '50')).toBe(true);
    expect(new URLSearchParams(window.location.search).get('offset')).toBe('50');
  }, T);

  it('a search the router wrote in quotes is read as the plain text', async () => {
    await mountAdmin('/models/pricing?q=%222024%22');
    expect(await screen.findByTestId('llm-proxy-search')).toHaveValue('2024');
    expect(pageRequests().map((params) => params.get('q'))).not.toContain('"2024"');
  }, T);

  it('a palette hit on the open page starts a new search: first page, no filter left over', async () => {
    await mountAdmin('/models/pricing?q=old&provider=zeta&offset=50');
    await screen.findByTestId('llm-proxy-models-pager');

    await openModelFromPalette('gpt');

    await waitFor(() => expect(screen.getByTestId('llm-proxy-search')).toHaveValue('gpt-0'));
    await waitFor(() => {
      const last = pageRequests().at(-1);
      expect(last?.get('q')).toBe('gpt-0');
      expect(last?.get('offset')).toBe('0');
      expect(last?.get('provider') ?? '').toBe('');
    });
    expect(window.location.pathname).toBe('/admin/app/models/pricing');
    expect(window.location.search).toBe('?q=gpt-0');
  }, T);

  it('Back after a palette hit restores the search that was there', async () => {
    await mountAdmin('/models/pricing?q=old&provider=zeta&offset=50');
    await screen.findByTestId('llm-proxy-models-pager');
    await openModelFromPalette('gpt');
    await waitFor(() => expect(window.location.search).toBe('?q=gpt-0'));

    window.history.back();

    await waitFor(() => expect(screen.getByTestId('llm-proxy-search')).toHaveValue('old'));
    await waitFor(() => {
      const last = pageRequests().at(-1);
      expect(last?.get('q')).toBe('old');
      expect(last?.get('offset')).toBe('50');
      expect(last?.get('provider')).toBe('zeta');
    });
  }, T);
});
