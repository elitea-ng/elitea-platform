/**
 * The Ask hook with a chosen model and a conversation (#3971), through the
 * real invoke path: what reaches `investigate`, and what the panel shows
 * when elitea-main refuses the model.
 *
 * Against the old hook these fail: it took no model, sent no history, and a
 * refused invoke surfaced as "eliteaFetch: 400 from …".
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

function serveAnswers(): Record<string, unknown>[] {
  const sent: Record<string, unknown>[] = [];
  server.use(
    http.post(INVOKE_ROUTE, async ({ request }) => {
      const body = (await request.json()) as { parameters: Record<string, unknown> };
      sent.push(body.parameters);
      return HttpResponse.json({ invocation_id: `inv-${sent.length}`, status: 'Started' });
    }),
    http.get(INVOCATION_ROUTE, ({ params }) => {
      const answer = { answer: `Answer ${String(params['invocationId'])}`, citations: [], entities: ['code:a'] };
      const result = JSON.stringify([
        { object_type: 'message', result_target: 'response', data: JSON.stringify(answer) },
      ]);
      return HttpResponse.json({ status: 'Completed', result });
    }),
  );
  return sent;
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('useInventoryAsk with a model and a conversation', () => {
  it('sends the chosen model, and the first answer as history on the second question', async () => {
    const sent = serveAnswers();
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET, { model: 'gpt-4.1-mini' }));

    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.turns).toHaveLength(1);
    });
    expect(result.current.turns[0]?.entityIds).toEqual(['code:a']);

    act(() => {
      result.current.ask('Who calls it?');
    });
    await waitFor(() => {
      expect(result.current.turns).toHaveLength(2);
    });
    expect(sent[0]).toEqual({ question: 'What places orders?', output_format: 'json', llm_model: 'gpt-4.1-mini' });
    expect(sent[1]).toMatchObject({
      question: 'Who calls it?',
      llm_model: 'gpt-4.1-mini',
      history: [
        { role: 'user', content: 'What places orders?' },
        { role: 'assistant', content: 'Answer inv-1' },
      ],
    });
  });

  it('sends no llm_model with the toolkit default', async () => {
    const sent = serveAnswers();
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET, { model: '' }));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(sent).toHaveLength(1);
    });
    expect(sent[0]).not.toHaveProperty('llm_model');
  });

  it('says the model is not available when elitea-main refuses it', async () => {
    server.use(
      http.post(INVOKE_ROUTE, () =>
        HttpResponse.json(
          { error: "Model not available: the chosen llm_model is not in this project's model catalogue." },
          { status: 400 },
        ),
      ),
    );
    const { result } = renderHookWithProviders(() => useInventoryAsk(TARGET, { model: 'not-in-catalogue' }));
    act(() => {
      result.current.ask('What places orders?');
    });
    await waitFor(() => {
      expect(result.current.error).toMatch(/not available in this project/);
    });
    expect(result.current.error).not.toMatch(/eliteaFetch/);
    expect(result.current.pendingQuestion).toBeNull();
  });
});
