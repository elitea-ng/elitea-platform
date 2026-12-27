/**
 * The Models and pricing list pages and filters on the server (issue 4198): a
 * catalogue of about 1800 models is reached page by page, the pager and the
 * filters speak the server's `limit`, `offset` and `total`, and the old
 * "Showing the first 200" cap notice is gone.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminWritableSection } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { ModelsTab } from './LlmProxyModelsTab';
import { renderAdminRoute } from './__tests__/testRouter';

const PROVIDERS = ['azure', 'openai', 'zeta'];
const TOTAL = 130;

let requests: URL[] = [];

function row(index: number, provider: string) {
  return {
    id: `id-${provider}-${index}`,
    provider,
    model_name: `model-${String(index).padStart(3, '0')}`,
    input_cost_per_1m_tokens: 1,
    output_cost_per_1m_tokens: 2,
    input_cost_per_1m_seconds: null,
    output_cost_per_1m_seconds: null,
    input_cost_per_1m_characters: null,
    output_cost_per_1m_characters: null,
    price_overridden: false,
    requests: 0,
    total_tokens: 0,
    cost_usd: 0,
  };
}

/** A server that pages `TOTAL` models, or `FILTERED` when a provider is chosen. */
const FILTERED = 12;

beforeEach(() => {
  requests = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/console/gateway/status', () => HttpResponse.json({ reachable: false })),
    http.get('*/console/gateway/models', ({ request }) => {
      const url = new URL(request.url);
      requests.push(url);
      const provider = url.searchParams.get('provider') ?? '';
      const limit = Number(url.searchParams.get('limit') ?? 50);
      const offset = Number(url.searchParams.get('offset') ?? 0);
      const total = provider === '' ? TOTAL : FILTERED;
      const items = Array.from({ length: Math.max(0, Math.min(limit, total - offset)) }, (_, i) =>
        row(offset + i, provider === '' ? 'azure' : provider),
      );
      return HttpResponse.json({
        window: '24h', items, unpriced: [], total, limit, offset, truncated: false, providers: PROVIDERS,
      });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
  window.history.replaceState(null, '', '/');
});

function renderTab() {
  return renderAdminRoute(
    <AdminWritableSection itemId={ADMIN_ITEM.modelsPricing}>
      <ModelsTab />
    </AdminWritableSection>,
  );
}

describe('Console › Models and pricing › paging', () => {
  it('shows the pager against the filtered total, with no cap notice', async () => {
    renderTab();

    const pager = await screen.findByTestId('llm-proxy-models-pager');
    expect(pager).toHaveTextContent('1–50 of 130');
    expect(screen.queryByTestId('llm-proxy-truncated')).not.toBeInTheDocument();
    expect(screen.queryByText(/Showing the first/i)).not.toBeInTheDocument();
    expect(requests[0]?.searchParams.get('limit')).toBe('50');
    expect(requests[0]?.searchParams.get('offset')).toBe('0');
  });

  it('asks for the next offset when the pager goes to the next page', async () => {
    renderTab();

    await userEvent.click(await screen.findByRole('button', { name: 'Next' }));

    await waitFor(() => expect(screen.getByTestId('llm-proxy-models-pager')).toHaveTextContent('51–100 of 130'));
    expect(requests.at(-1)?.searchParams.get('offset')).toBe('50');
    expect(window.location.search).toContain('offset=50');
  });

  it('a provider filter goes back to the first page and narrows the total', async () => {
    renderTab();
    await userEvent.click(await screen.findByRole('button', { name: 'Next' }));
    await waitFor(() => expect(requests.at(-1)?.searchParams.get('offset')).toBe('50'));

    await userEvent.click(screen.getByRole('combobox', { name: 'Provider' }));
    await userEvent.click(await screen.findByRole('option', { name: 'zeta' }));

    await waitFor(() => {
      const last = requests.at(-1);
      expect(last?.searchParams.get('provider')).toBe('zeta');
      expect(last?.searchParams.get('offset')).toBe('0');
    });
    // 12 models fit on one page, so the pager is gone.
    await waitFor(() => expect(screen.queryByTestId('llm-proxy-models-pager')).not.toBeInTheDocument());
    expect(window.location.search).toContain('provider=zeta');
    expect(window.location.search).not.toContain('offset');
  });

  it('sends the used and overridden toggles to the server and returns to page one', async () => {
    renderTab();
    await userEvent.click(await screen.findByRole('button', { name: 'Next' }));
    await waitFor(() => expect(requests.at(-1)?.searchParams.get('offset')).toBe('50'));

    await userEvent.click(screen.getByRole('checkbox', { name: 'Used in this window' }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Price overridden' }));

    await waitFor(() => {
      const last = requests.at(-1);
      expect(last?.searchParams.get('used_only')).toBe('true');
      expect(last?.searchParams.get('overridden_only')).toBe('true');
      expect(last?.searchParams.get('offset')).toBe('0');
    });
  });

  it('restores the page and the filters from the address', async () => {
    window.history.replaceState(null, '', '/?provider=openai&offset=0&size=25&used=true');
    renderTab();

    await waitFor(() => expect(requests.length).toBeGreaterThan(0));
    const first = requests[0];
    expect(first?.searchParams.get('provider')).toBe('openai');
    expect(first?.searchParams.get('used_only')).toBe('true');
    expect(first?.searchParams.get('limit')).toBe('25');
    expect(within(await screen.findByTestId('llm-proxy-models-table')).getAllByRole('row').length).toBeGreaterThan(1);
  });

  it('changes the page size from the pager', async () => {
    renderTab();
    await screen.findByTestId('llm-proxy-models-pager');

    await userEvent.click(screen.getByRole('combobox', { name: 'Rows per page' }));
    await userEvent.click(await screen.findByRole('option', { name: '100' }));

    await waitFor(() => expect(requests.at(-1)?.searchParams.get('limit')).toBe('100'));
    expect(await screen.findByTestId('llm-proxy-models-pager')).toHaveTextContent('1–100 of 130');
  });

  it('keeps the provider label above "All providers", not over it', async () => {
    renderTab();
    await screen.findByTestId('llm-proxy-models-pager');
    const [labelId = ''] = (screen.getByRole('combobox', { name: /Provider/ }).getAttribute('aria-labelledby') ?? '').split(' ');
    const label = document.getElementById(labelId);
    expect(label).toHaveTextContent('Provider');
    expect(label).toHaveAttribute('data-shrink', 'true');
  });

  it('keeps the usage window in the address, and never shows the figures of another window', async () => {
    window.history.replaceState(null, '', '/?window=30d&used=true');
    renderTab();
    expect(await screen.findByText('model-000')).toBeInTheDocument();
    expect(requests[0]?.searchParams.get('window')).toBe('30d');

    server.use(http.get('*/console/gateway/models', () => new Promise<never>(() => undefined)));
    await userEvent.click(screen.getByRole('combobox', { name: 'Usage window' }));
    await userEvent.click(await screen.findByRole('option', { name: '7d' }));

    await waitFor(() => expect(screen.queryByText('model-000')).not.toBeInTheDocument());
    expect(new URLSearchParams(window.location.search).get('window')).toBe('7d');
  });

  it('stays on the page when the server could not read the catalogue', async () => {
    window.history.replaceState(null, '', '/?offset=50');
    server.use(
      http.get('*/console/gateway/models', ({ request }) => {
        requests.push(new URL(request.url));
        return HttpResponse.json({ window: '24h', items: [], unpriced: [], total: 0, error: 'timeout', truncated: false });
      }),
    );
    renderTab();
    expect(await screen.findByTestId('llm-proxy-models-error')).toHaveTextContent('timeout');
    expect(new URLSearchParams(window.location.search).get('offset')).toBe('50');
    expect(requests.map((url) => url.searchParams.get('offset'))).toEqual(['50']);
  });
});
