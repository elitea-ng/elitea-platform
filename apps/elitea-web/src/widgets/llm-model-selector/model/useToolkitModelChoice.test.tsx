/**
 * The toolkit chat model choice (#3971, #3990): "Default (<the toolkit's model>)" first, then
 * the user's catalogue; the default sends no `llm_model`; the choice lasts
 * the session for this toolkit.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { act, renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { TOOLKIT_DEFAULT_ID, useToolkitModelChoice } from './useToolkitModelChoice';

const useAskModelChoice = (projectId: string, toolkitId: string, toolkitModel: string) =>
  useToolkitModelChoice({ scope: 'inventory', projectId, toolkitId, toolkitModel });

const BASE = 'http://elitea.test/api/v2';

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

function serveCatalogue(): void {
  server.use(
    http.get(`${BASE}/configurations/models/:projectId`, () =>
      HttpResponse.json({
        total: 2,
        default_model_name: 'gpt-4o-mini',
        items: [
          { name: 'gpt-4o-mini', project_id: '00000007-0000-4000-8001-000000000000', display_name: 'GPT-4o mini' },
          { name: 'claude-sonnet', project_id: '00000007-0000-4000-8001-000000000000', display_name: 'Sonnet' },
        ],
      }),
    ),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  window.sessionStorage.clear();
});
afterEach(() => {
  resetGeneratedClient();
});

describe('useToolkitModelChoice', () => {
  it('offers the toolkit default first, then the catalogue, and sends nothing for the default', async () => {
    serveCatalogue();
    const { result } = renderHook(() => useAskModelChoice('7', '42', 'openai/gpt-4o-mini'), { wrapper });
    await waitFor(() => {
      expect(result.current.models).toHaveLength(3);
    });
    expect(result.current.models[0]).toMatchObject({ id: TOOLKIT_DEFAULT_ID, display_name: 'Default (gpt-4o-mini)' });
    expect(result.current.models.slice(1).map((model) => model.name)).toEqual(['gpt-4o-mini', 'claude-sonnet']);
    expect(result.current.selected.id).toBe(TOOLKIT_DEFAULT_ID);
    expect(result.current.value).toBe('');
  });

  it('keeps a chosen model for the session, per toolkit, and returns to the default', async () => {
    serveCatalogue();
    const first = renderHook(() => useAskModelChoice('7', '42', ''), { wrapper });
    await waitFor(() => {
      expect(first.result.current.models).toHaveLength(3);
    });
    const sonnet = first.result.current.models.find((model) => model.name === 'claude-sonnet');
    act(() => {
      if (sonnet !== undefined) first.result.current.onSelect(sonnet);
    });
    expect(first.result.current.value).toBe('claude-sonnet');
    first.unmount();

    const again = renderHook(() => useAskModelChoice('7', '42', ''), { wrapper });
    expect(again.result.current.value).toBe('claude-sonnet');
    const other = renderHook(() => useAskModelChoice('7', '43', ''), { wrapper });
    expect(other.result.current.value).toBe('');

    const fallback = again.result.current.models[0];
    act(() => {
      if (fallback !== undefined) again.result.current.onSelect(fallback);
    });
    expect(again.result.current.value).toBe('');
    expect(again.result.current.models[0]?.display_name).toBe('Default (toolkit)');
  });

  it("shows the new toolkit's own choice when the toolkit changes under the same mounted page", async () => {
    serveCatalogue();
    window.sessionStorage.clear();
    const view = renderHook(({ toolkit }: { toolkit: string }) => useAskModelChoice('7', toolkit, ''), {
      wrapper,
      initialProps: { toolkit: '42' },
    });
    await waitFor(() => {
      expect(view.result.current.models).toHaveLength(3);
    });
    const sonnet = view.result.current.models.find((model) => model.name === 'claude-sonnet');
    act(() => {
      if (sonnet !== undefined) view.result.current.onSelect(sonnet);
    });
    view.rerender({ toolkit: '43' });
    expect(view.result.current.value).toBe('');
    view.rerender({ toolkit: '42' });
    expect(view.result.current.value).toBe('claude-sonnet');
  });

  it('answers with the default when the remembered model has left the catalogue', async () => {
    serveCatalogue();
    const keys = (): string[] => Object.keys(window.sessionStorage);
    const first = renderHook(() => useAskModelChoice('7', '42', ''), { wrapper });
    await waitFor(() => {
      expect(first.result.current.models).toHaveLength(3);
    });
    const sonnet = first.result.current.models.find((model) => model.name === 'claude-sonnet');
    act(() => {
      if (sonnet !== undefined) first.result.current.onSelect(sonnet);
    });
    first.unmount();
    expect(keys().length).toBe(1);
    // An admin removes the model.
    server.use(
      http.get(`${BASE}/configurations/models/:projectId`, () =>
        HttpResponse.json({ total: 1, items: [{ name: 'gpt-4o-mini', project_id: '00000007-0000-4000-8001-000000000000', display_name: 'GPT-4o mini' }] }),
      ),
    );
    const later = renderHook(() => useAskModelChoice('7', '42', ''), { wrapper });
    await waitFor(() => {
      expect(later.result.current.models).toHaveLength(2);
    });
    expect(later.result.current.value).toBe('');
  });

  it('keeps each kind of toolkit chat apart, under the storage key Inventory always used', async () => {
    serveCatalogue();
    const inventory = renderHook(() => useAskModelChoice('7', '42', ''), { wrapper });
    await waitFor(() => {
      expect(inventory.result.current.models).toHaveLength(3);
    });
    const sonnet = inventory.result.current.models.find((model) => model.name === 'claude-sonnet');
    act(() => {
      if (sonnet !== undefined) inventory.result.current.onSelect(sonnet);
    });
    const keys = Object.keys(window.sessionStorage);
    expect(keys.some((key) => key.endsWith('inventory.askModel.7.42'))).toBe(true);
    const wiki = renderHook(
      () => useToolkitModelChoice({ scope: 'deepwiki', projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', toolkitModel: '' }),
      { wrapper },
    );
    expect(wiki.result.current.value).toBe('');
  });
});
