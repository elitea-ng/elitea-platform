import { waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderHookWithProviders } from '../../__tests__/testUtils';
import { useKeepReadyPlan } from './useKeepReadyPlan';

const schemas = {
  github: { properties: { selected_tools: { definition_tokens: { a: 1_500 } } } },
  jira: { properties: { selected_tools: { definition_tokens: { b: 1_000 } } } },
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json(schemas)),
    http.get('/api/v2/elitea_core/runtime_capabilities', () =>
      HttpResponse.json({ worker: 'rust', internal_tools: {}, hidden_toolkit_types: [], internal_tool_tokens: { planner: 400 } }),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

const tools = [
  { type: 'github', keep_ready: true, settings: { selected_tools: ['a'] } },
  { type: 'jira', keep_ready: true, settings: { selected_tools: ['b'] } },
  { type: 'github', settings: { selected_tools: ['a'] } },
];

describe('useKeepReadyPlan', () => {
  it('offers nothing when the page does not keep anything ready', () => {
    const { result } = renderHookWithProviders(() => useKeepReadyPlan({ projectId: '1', tools, keepReady: undefined }));
    expect(result.current.modules).toBeUndefined();
    expect(result.current.toolkit(0)).toBeUndefined();
  });

  it('shows the server numbers and warns about the ones past a fifth of the model, in page order', async () => {
    const { result } = renderHookWithProviders(() =>
      useKeepReadyPlan({ projectId: '1', tools, keepReady: { modules: ['planner'], onModulesChange: vi.fn(), windowTokens: 10_000 } }),
    );
    await waitFor(() => expect(result.current.modules?.tokens).toEqual({ planner: 400 }));
    await waitFor(() => expect(result.current.toolkit(0)?.tokens).toBe(1_500));
    // A fifth of 10,000 is 2,000: the first toolkit (1,500) fits, the second (1,000) does not, and neither does the module after it.
    expect(result.current.toolkit(0)).toEqual({ tokens: 1_500, doesNotFit: false, fitUnknown: false });
    expect(result.current.toolkit(1)).toEqual({ tokens: 1_000, doesNotFit: true, fitUnknown: false });
    expect(result.current.toolkit(2)?.doesNotFit).toBe(false);
    expect(result.current.modules?.tokens).toEqual({ planner: 400 });
    expect([...(result.current.modules?.doNotFit ?? [])]).toEqual(['planner']);
  });

  it('warns about nothing when the size of the model is not known', async () => {
    const { result } = renderHookWithProviders(() =>
      useKeepReadyPlan({ projectId: '1', tools, keepReady: { modules: ['planner'], onModulesChange: vi.fn(), windowTokens: undefined } }),
    );
    await waitFor(() => expect(result.current.toolkit(1)?.tokens).toBe(1_000));
    expect(result.current.toolkit(1)?.doesNotFit).toBe(false);
    expect(result.current.modules?.doNotFit.size).toBe(0);
  });
});
