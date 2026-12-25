import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useChatModelSettings } from './useChatModelSettings';

const BASE = '/api/v2';

function wrapper({ children }: { readonly children: ReactNode }): ReactNode {
  return <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>;
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/configurations/models/:projectId`, () =>
      HttpResponse.json({ items: [], default_model_name: '' }),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('useChatModelSettings', () => {
  it('loads the persisted values and saves model and loop settings to their separate records', async () => {
    let participantBody: unknown;
    let conversationBody: unknown;
    server.use(
      http.put(`${BASE}/elitea_core/entity_settings/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000/p-user`, async ({ request }) => {
        participantBody = await request.json();
        return HttpResponse.json({ entity_settings: participantBody });
      }),
      http.put(`${BASE}/elitea_core/conversation/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, async ({ request }) => {
        conversationBody = await request.json();
        return HttpResponse.json({ id: '00000005-0000-4000-8001-000000000000', name: 'Conversation', meta: (conversationBody as { meta?: unknown }).meta });
      }),
    );
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      meta: { persona: 'qa', steps_limit: 12 },
      participants: [{
        id: 'p-user',
        entity_name: 'user',
        entity_meta: { id: '00000009-0000-4000-8001-000000000000' },
        entity_settings: {
          variables: { locale: 'en' },
          llm_settings: { model_name: 'gpt-5.4-mini', model_project_id: '00000077-0000-4000-8001-000000000000', temperature: 0.2, max_tokens: 4000 },
        },
      }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    expect(result.current.settings).toMatchObject({
      model_name: 'gpt-5.4-mini',
      model_project_id: '00000077-0000-4000-8001-000000000000',
      temperature: 0.2,
      max_tokens: 4000,
      steps_limit: 12,
    });

    act(() => {
      result.current.onSetSettings({ temperature: 0.8, max_tokens: 2048, steps_limit: 8 });
    });

    expect(result.current.settings).toMatchObject({ temperature: 0.8, max_tokens: 2048, steps_limit: 8 });
    await waitFor(() => expect(participantBody).toBeDefined());
    await waitFor(() => expect(conversationBody).toBeDefined());
    expect(participantBody).toStrictEqual({
      variables: { locale: 'en' },
      llm_settings: {
        model_name: 'gpt-5.4-mini',
        model_project_id: '00000077-0000-4000-8001-000000000000',
        temperature: 0.8,
        max_tokens: 2048,
      },
    });
    expect(conversationBody).toStrictEqual({ meta: { persona: 'qa', steps_limit: 8 } });
  });

  it.each([
    ['high', null],
    ['off', 0.6],
  ] as const)('saves reasoning %s with a compatible temperature', async (effort, temperature) => {
    // The mock refuses the pair the way participant_settings.go does, so a
    // regression shows as onError and a rolled-back effort, not only a body.
    const writes = vi.fn();
    let catalogueServed = false;
    server.use(
      http.put(`${BASE}/elitea_core/entity_settings/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000/p-user`, async ({ request }) => {
        const body = await request.json() as { llm_settings: Record<string, unknown> };
        writes(body.llm_settings);
        const settings = body.llm_settings;
        if (settings['reasoning_effort'] !== 'off' && settings['temperature'] != null) {
          return HttpResponse.json({ error: 'temperature is not allowed together with reasoning_effort' }, { status: 400 });
        }
        return HttpResponse.json({ entity_settings: body });
      }),
      http.put(`${BASE}/elitea_core/conversation/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '00000005-0000-4000-8001-000000000000' })),
      http.get(`${BASE}/configurations/models/00000077-0000-4000-8001-000000000000`, () => {
        catalogueServed = true;
        return HttpResponse.json({ items: [{ name: 'gpt-5.4', project_id: '00000001-0000-4000-8001-000000000000', default: true }], default_model_name: '' });
      }),
    );
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      participants: [{
        id: 'p-user',
        entity_name: 'user',
        entity_meta: { id: '00000009-0000-4000-8001-000000000000' },
        entity_settings: { llm_settings: { model_name: 'gpt-5.4', model_project_id: '00000001-0000-4000-8001-000000000000', temperature: 0.6 } },
      }],
    };
    const onError = vi.fn();
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000', onError }),
      { wrapper },
    );

    // The catalogue arriving re-seeds the settings; apply after it, as a person would.
    await waitFor(() => expect(catalogueServed).toBe(true));
    await act(async () => { await Promise.resolve(); });
    act(() => result.current.onSetSettings({ reasoning_effort: effort }));
    await waitFor(() => expect(writes).toHaveBeenCalledWith(expect.objectContaining({
      reasoning_effort: effort,
      temperature,
    })));
    expect(result.current.settings['reasoning_effort']).toBe(effort);
    expect(onError).not.toHaveBeenCalled();
  });

  it('uses a new conversation default without attempting persistence before the conversation exists', async () => {
    let writes = 0;
    server.use(
      http.put(`${BASE}/elitea_core/*`, () => {
        writes += 1;
        return HttpResponse.json({});
      }),
    );
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation: { isNew: true }, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    expect(result.current.settings).toMatchObject({
      temperature: 0.6,
      max_tokens: -1,
      steps_limit: 25,
    });
    act(() => {
      result.current.onSetSettings({ max_tokens: 1024, steps_limit: 6 });
    });
    await Promise.resolve();
    expect(result.current.settings).toMatchObject({ max_tokens: 1024, steps_limit: 6 });
    expect(writes).toBe(0);
  });

  it('does not pin a chat with no saved model to the current project (UI-PD-2)', () => {
    // The project default is a model SHARED from project 1. Defaulting
    // model_project_id to the chat's project 77 made the picker look for it in
    // 77, find nothing and show "None".
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      participants: [{ id: 'p-user', entity_name: 'user', entity_meta: { id: '00000009-0000-4000-8001-000000000000' }, entity_settings: {} }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    expect(result.current.settings).not.toHaveProperty('model_project_id');
    expect(result.current.settings).not.toHaveProperty('model_name');
  });

  it('keeps a saved shared model with its own project', () => {
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      participants: [{
        id: 'p-user',
        entity_name: 'user',
        entity_meta: { id: '00000009-0000-4000-8001-000000000000' },
        entity_settings: { llm_settings: { model_name: 'gpt-shared', model_project_id: '00000001-0000-4000-8001-000000000000' } },
      }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    expect(result.current.settings).toMatchObject({ model_name: 'gpt-shared', model_project_id: '00000001-0000-4000-8001-000000000000' });
  });

  it('does not inject default temperature when reasoning_effort is set or selected model supports reasoning', async () => {
    server.use(
      http.get(`${BASE}/configurations/models/00000077-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({
          items: [
            { name: 'global.openai.gpt-6-luna', project_id: '00000001-0000-4000-8001-000000000000', default: true, supports_reasoning: true },
          ],
          default_model_name: 'global.openai.gpt-6-luna',
        }),
      ),
    );
    const reasoningEffortConversation = {
      id: '6',
      participants: [{
        id: 'p-user',
        entity_name: 'user',
        entity_meta: { id: '00000009-0000-4000-8001-000000000000' },
        entity_settings: { llm_settings: { reasoning_effort: 'medium', temperature: null } },
      }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation: reasoningEffortConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    expect(result.current.settings).not.toHaveProperty('temperature');
    expect(result.current.settings['reasoning_effort']).toBe('medium');

    const freshReasoning = { isNew: true };
    const { result: freshResult } = renderHook(
      () => useChatModelSettings({ activeConversation: freshReasoning, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );
    await waitFor(() => expect(freshResult.current.settings).not.toHaveProperty('temperature'));
  });

  it('falls back to catalog default and strips incompatible temperature when saved model is retired', async () => {
    server.use(
      http.get(`${BASE}/configurations/models/00000077-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({
          items: [
            { name: 'global.openai.gpt-6-luna', project_id: '00000001-0000-4000-8001-000000000000', default: true, supports_reasoning: true },
          ],
          default_model_name: 'global.openai.gpt-6-luna',
        }),
      ),
    );
    const activeConversation = {
      id: '7',
      participants: [{
        id: 'p-user',
        entity_name: 'user',
        entity_meta: { id: '00000009-0000-4000-8001-000000000000' },
        entity_settings: { llm_settings: { model_name: 'retired-haiku', model_project_id: '00000001-0000-4000-8001-000000000000', temperature: 0.6 } },
      }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    await waitFor(() => expect(result.current.settings['model_name']).toBe('global.openai.gpt-6-luna'));
    expect(result.current.settings['model_project_id']).toBe('00000001-0000-4000-8001-000000000000');
    expect(result.current.settings['temperature']).toBeNull();
  });

  it('preserves temperature: null without injecting DEFAULT_TEMPERATURE when falling back to a sampling-restricted model with supports_reasoning false', async () => {
    server.use(
      http.get(`${BASE}/configurations/models/00000077-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({
          items: [
            { name: 'claude-sonnet-5', project_id: '00000001-0000-4000-8001-000000000000', default: true, supports_reasoning: false },
          ],
          default_model_name: 'claude-sonnet-5',
        }),
      ),
    );
    const activeConversation = {
      id: '8',
      participants: [{
        id: 'p-user',
        entity_name: 'user',
        entity_meta: { id: '00000009-0000-4000-8001-000000000000' },
        entity_settings: { llm_settings: { model_name: 'retired-haiku', model_project_id: '00000001-0000-4000-8001-000000000000', temperature: 0.6 } },
      }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    await waitFor(() => expect(result.current.settings['model_name']).toBe('claude-sonnet-5'));
    expect(result.current.settings['model_project_id']).toBe('00000001-0000-4000-8001-000000000000');
    expect(result.current.settings['temperature']).toBeNull();
  });

  it('sends temperature null when the dialog applies a reasoning effort over a seeded temperature (issue 3690)', async () => {
    let catalogueServed = false;
    let participantBody: { llm_settings?: Record<string, unknown> } | undefined;
    server.use(
      http.put(`${BASE}/elitea_core/entity_settings/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000/p-user`, async ({ request }) => {
        participantBody = await request.json() as typeof participantBody;
        return HttpResponse.json({ entity_settings: participantBody });
      }),
      http.put(`${BASE}/elitea_core/conversation/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '00000005-0000-4000-8001-000000000000' })),
      http.get(`${BASE}/configurations/models/00000077-0000-4000-8001-000000000000`, () => {
        catalogueServed = true;
        return HttpResponse.json({ items: [{ name: 'global.openai.gpt-5.6-terra', project_id: '00000001-0000-4000-8001-000000000000', default: true }], default_model_name: '' });
      }),
    );
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      participants: [{
        id: 'p-user',
        entity_name: 'user',
        entity_meta: { id: '00000009-0000-4000-8001-000000000000' },
        entity_settings: { llm_settings: { model_name: 'global.openai.gpt-5.6-terra', model_project_id: '00000001-0000-4000-8001-000000000000', temperature: 0.6 } },
      }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    // The catalogue arriving re-seeds the settings; apply after it, as a person would.
    await waitFor(() => expect(catalogueServed).toBe(true));
    await act(async () => { await Promise.resolve(); });
    // The dialog applies its whole form: the seeded temperature AND the new effort.
    act(() => {
      result.current.onSetSettings({ ...result.current.settings, reasoning_effort: 'high' });
    });

    await waitFor(() => expect(participantBody).toBeDefined());
    expect(participantBody?.llm_settings).toMatchObject({ reasoning_effort: 'high', temperature: null });
    expect(result.current.settings).toMatchObject({ reasoning_effort: 'high', temperature: null });
    expect(result.current.error).toBeUndefined();
  });

  it('keeps the temperature beside reasoning effort off', async () => {
    let participantBody: { llm_settings?: Record<string, unknown> } | undefined;
    server.use(
      http.put(`${BASE}/elitea_core/entity_settings/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000/p-user`, async ({ request }) => {
        participantBody = await request.json() as typeof participantBody;
        return HttpResponse.json({ entity_settings: participantBody });
      }),
      http.put(`${BASE}/elitea_core/conversation/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '00000005-0000-4000-8001-000000000000' })),
    );
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      participants: [{ id: 'p-user', entity_name: 'user', entity_meta: { id: '00000009-0000-4000-8001-000000000000' }, entity_settings: { llm_settings: { temperature: 0.6 } } }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    act(() => {
      result.current.onSetSettings({ temperature: 0.3, reasoning_effort: 'off' });
    });

    await waitFor(() => expect(participantBody).toBeDefined());
    expect(participantBody?.llm_settings).toMatchObject({ reasoning_effort: 'off', temperature: 0.3 });
  });

  it('brings the default temperature back when the effort returns to off', async () => {
    let participantBody: { llm_settings?: Record<string, unknown> } | undefined;
    server.use(
      http.put(`${BASE}/elitea_core/entity_settings/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000/p-user`, async ({ request }) => {
        participantBody = await request.json() as typeof participantBody;
        return HttpResponse.json({ entity_settings: participantBody });
      }),
      http.put(`${BASE}/elitea_core/conversation/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '00000005-0000-4000-8001-000000000000' })),
    );
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      participants: [{ id: 'p-user', entity_name: 'user', entity_meta: { id: '00000009-0000-4000-8001-000000000000' }, entity_settings: { llm_settings: { reasoning_effort: 'high', temperature: null } } }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    act(() => {
      result.current.onSetSettings({ reasoning_effort: 'off', temperature: null });
    });

    await waitFor(() => expect(participantBody).toBeDefined());
    expect(participantBody?.llm_settings).toMatchObject({ reasoning_effort: 'off', temperature: 0.6 });
  });

  it('does not seed a temperature beside a saved reasoning effort', () => {
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      participants: [{ id: 'p-user', entity_name: 'user', entity_meta: { id: '00000009-0000-4000-8001-000000000000' }, entity_settings: { llm_settings: { reasoning_effort: 'high', temperature: 0.6 } } }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000' }),
      { wrapper },
    );

    expect(result.current.settings).toMatchObject({ reasoning_effort: 'high', temperature: null });
  });

  it('surfaces HTTP 400 errors and reconciles local state instead of silently swallowing failures', async () => {
    server.use(
      http.put(`${BASE}/elitea_core/entity_settings/prompt_lib/00000077-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000/p-user`, () =>
        HttpResponse.json({ error: 'temperature is not allowed together with reasoning_effort' }, { status: 400 }),
      ),
    );
    const onError = vi.fn();
    const activeConversation = {
      id: '00000005-0000-4000-8001-000000000000',
      participants: [{
        id: 'p-user',
        entity_name: 'user',
        entity_meta: { id: '00000009-0000-4000-8001-000000000000' },
        entity_settings: { llm_settings: { model_name: 'gpt-5.4', model_project_id: '00000001-0000-4000-8001-000000000000', reasoning_effort: 'medium' } },
      }],
    };
    const { result } = renderHook(
      () => useChatModelSettings({ activeConversation, projectId: '00000077-0000-4000-8001-000000000000', userId: '00000009-0000-4000-8001-000000000000', onError }),
      { wrapper },
    );

    act(() => {
      result.current.onSetSettings({ temperature: 0.6 });
    });

    await waitFor(() => expect(result.current.error).toBe('temperature is not allowed together with reasoning_effort'));
    expect(onError).toHaveBeenCalledWith('temperature is not allowed together with reasoning_effort');
    expect(result.current.settings).not.toHaveProperty('temperature');
    expect(result.current.settings['reasoning_effort']).toBe('medium');

    act(() => {
      result.current.clearError();
    });
    expect(result.current.error).toBeUndefined();
  });
});
