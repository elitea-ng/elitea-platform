import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { usePipelineYamlStore } from '../../model/pipelineYamlStore';
import { toDefinitionErrorState, usePipelineDefinitionErrorQuery } from './usePipelineDefinitionErrorQuery';

function wrapper({ children }: { children: ReactNode }) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

const URL = '*/elitea_core/version_validator/prompt_lib/:projectId/:applicationId/:versionId';
const scope = { projectId: '00000001-0000-4000-8001-000000000000', applicationId: '00000002-0000-4000-8001-000000000000', versionId: '00000003-0000-4000-8001-000000000000' };
const refusal = {
  code: 'pipeline.definition_invalid',
  message: 'Node "echo": input "not_declared" is not declared in state.',
  node: 'echo',
  field: 'input',
  reason: 'input "not_declared" is not declared in state',
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  usePipelineYamlStore.setState({ initYamlCode: 'a: 1' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('toDefinitionErrorState', () => {
  it('takes the first entry with a sentence and none for an empty or absent list', () => {
    expect(toDefinitionErrorState(undefined)).toBeNull();
    expect(toDefinitionErrorState([])).toBeNull();
    expect(toDefinitionErrorState([{ code: 'x', message: '' }])).toBeNull();
    expect(toDefinitionErrorState([refusal])).toEqual({ message: refusal.message, node: 'echo', reason: refusal.reason });
  });
});

describe('usePipelineDefinitionErrorQuery', () => {
  it('gives the first definition error the validator answers, not keyed by toolkit', async () => {
    server.use(
      http.get(URL, () =>
        HttpResponse.json({ valid: false, toolkit_errors: [{ type: 'value_error', loc: ['tools', 7, '__root__'], msg: 'bad credential' }], definition_errors: [refusal] }),
      ),
    );
    const { result } = renderHook(() => usePipelineDefinitionErrorQuery(scope), { wrapper });
    await waitFor(() => expect(result.current).not.toBeNull());
    expect(result.current?.message).toBe(refusal.message);
    expect(result.current?.node).toBe('echo');
  });

  it('is null for a valid answer and for an older server without the field', async () => {
    server.use(http.get(URL, () => HttpResponse.json({ valid: true, toolkit_errors: [] })));
    const { result } = renderHook(() => usePipelineDefinitionErrorQuery(scope), { wrapper });
    await waitFor(() => expect(result.current).toBeNull());
  });

  it('asks again when the saved YAML changes and the alert goes away once the definition is valid', async () => {
    let calls = 0;
    server.use(
      http.get(URL, () => {
        calls += 1;
        return HttpResponse.json({ valid: calls > 1, toolkit_errors: [], definition_errors: calls > 1 ? [] : [refusal] });
      }),
    );
    const { result } = renderHook(() => usePipelineDefinitionErrorQuery(scope), { wrapper });
    await waitFor(() => expect(result.current).not.toBeNull());
    act(() => usePipelineYamlStore.setState({ initYamlCode: 'a: 2' }));
    await waitFor(() => expect(result.current).toBeNull());
    expect(calls).toBe(2);
  });
});
