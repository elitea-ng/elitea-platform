/**
 * The estimate of a run is a clone on the engine that only this screen
 * follows (issue 3889). A closed dialog, a second click and a left screen
 * must each stop that clone, not only the polling here: otherwise every
 * cancelled estimate keeps a full clone running for up to ten minutes.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { act, waitFor } from '@testing-library/react';

import type { InventoryTarget } from '@/entities/inventory';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderHookWithProviders } from '../__tests__/testUtils';
import { useIngestionEstimate } from './useIngestionEstimate';

const BASE = 'http://elitea.test/api/v2';
const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;

const TARGET: InventoryTarget = {
  projectId: '00000007-0000-4000-8001-000000000000',
  toolkitId: '00000042-0000-4000-8001-000000000000',
  settings: { bucket: 'graphs', llm_model: 'gpt-5' },
};

/** Start every estimate as `est-<n>`, keep it running, and record the cancels. */
function serveRunningEstimates(): { readonly cancelled: string[] } {
  const cancelled: string[] = [];
  let started = 0;
  server.use(
    http.post(INVOKE_ROUTE, () => {
      started += 1;
      return HttpResponse.json({ invocation_id: `est-${String(started)}`, status: 'Started' });
    }),
    http.get(INVOCATION_ROUTE, () => HttpResponse.json({ status: 'InProgress' })),
    http.delete(INVOCATION_ROUTE, ({ params }) => {
      cancelled.push(String(params['invocationId']));
      return new HttpResponse(null, { status: 204 });
    }),
  );
  return { cancelled };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('useIngestionEstimate', () => {
  it('names the source by its row id, a number, as the facade reads it (issue 3901)', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.post(INVOKE_ROUTE, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({ invocation_id: 'est-1', status: 'Started' });
      }),
      http.get(INVOCATION_ROUTE, () => HttpResponse.json({ status: 'InProgress' })),
      http.delete(INVOCATION_ROUTE, () => new HttpResponse(null, { status: 204 })),
    );
    const { result } = renderHookWithProviders(() => useIngestionEstimate(TARGET));
    act(() => {
      result.current.request('00009010-0000-4000-8001-000000000000');
    });
    await waitFor(() => {
      expect(bodies).toHaveLength(1);
    });
    expect(bodies[0]).toMatchObject({
      parameters: { toolkit_id: '00009010-0000-4000-8001-000000000000', estimate_only: true, output_format: 'json' },
    });
    act(() => {
      result.current.clear();
    });
  });

  it('reads the estimate the engine answers', async () => {
    const estimate = { files: 12, files_selected: 12, bytes: 48_000, chunks: 60, model_calls: 132,
      threshold: { files: 2000, chunks: 20_000 }, confirmation_required: false };
    server.use(
      http.post(INVOKE_ROUTE, () => HttpResponse.json({ invocation_id: 'est-1', status: 'Started' })),
      http.get(INVOCATION_ROUTE, () =>
        HttpResponse.json({
          status: 'Completed',
          result: JSON.stringify([
            { object_type: 'message', result_target: 'response', data: JSON.stringify(estimate) },
          ]),
        }),
      ),
    );
    const { result } = renderHookWithProviders(() => useIngestionEstimate(TARGET));
    act(() => {
      result.current.request('00009010-0000-4000-8001-000000000000');
    });
    await waitFor(
      () => {
        expect(result.current.estimate).toMatchObject({ files: 12, modelCalls: 132, thresholdFiles: 2000 });
      },
      { timeout: 5000 },
    );
    expect(result.current.isPending).toBe(false);
    expect(result.current.error).toBeNull();
    expect(result.current.sourceId).toBe('00009010-0000-4000-8001-000000000000');
  });

  it('reports an estimate the engine refused', async () => {
    server.use(
      http.post(INVOKE_ROUTE, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })),
    );
    const { result } = renderHookWithProviders(() => useIngestionEstimate(TARGET));
    act(() => {
      result.current.request('00009010-0000-4000-8001-000000000000');
    });
    await waitFor(() => {
      expect(result.current.error).not.toBeNull();
    });
    expect(result.current.isPending).toBe(false);
    expect(result.current.estimate).toBeNull();
  });

  it('stops the engine estimate when the dialog is closed', async () => {
    const { cancelled } = serveRunningEstimates();
    const { result } = renderHookWithProviders(() => useIngestionEstimate(TARGET));
    act(() => {
      result.current.request('00009010-0000-4000-8001-000000000000');
    });
    // Close only after the invocation exists: there is nothing to stop before.
    await new Promise((resolve) => setTimeout(resolve, 50));
    act(() => {
      result.current.clear();
    });
    await waitFor(() => {
      expect(cancelled).toEqual(['est-1']);
    });
    expect(result.current.isPending).toBe(false);
  });

  it('stops the replaced estimate when another source is asked for', async () => {
    const { cancelled } = serveRunningEstimates();
    const { result } = renderHookWithProviders(() => useIngestionEstimate(TARGET));
    act(() => {
      result.current.request('00009010-0000-4000-8001-000000000000');
    });
    await new Promise((resolve) => setTimeout(resolve, 50));
    act(() => {
      result.current.request('9011');
    });
    await waitFor(() => {
      expect(cancelled).toEqual(['est-1']);
    });
    expect(result.current.sourceId).toBe('9011');
  });

  it('stops the engine estimate when the screen goes away', async () => {
    const { cancelled } = serveRunningEstimates();
    const { result, unmount } = renderHookWithProviders(() => useIngestionEstimate(TARGET));
    act(() => {
      result.current.request('00009010-0000-4000-8001-000000000000');
    });
    await new Promise((resolve) => setTimeout(resolve, 50));
    unmount();
    await waitFor(() => {
      expect(cancelled).toEqual(['est-1']);
    });
  });
});
