import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { createElement, type ReactNode } from 'react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { RuntimeCapabilities } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useOrchestratorModeState } from './useOrchestratorModeState';

// The server's answer about Auto-discovery, which the hook reads from the
// deployment's runtime capabilities.
let capabilities: Partial<RuntimeCapabilities>;

beforeEach(() => {
  capabilities = {};
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(http.get('/api/v2/elitea_core/runtime_capabilities', () => HttpResponse.json(capabilities)));
});

afterEach(() => {
  resetGeneratedClient();
});

interface Props { readonly key?: string | undefined; readonly createdKey?: string | undefined }

function mount(initialProps: Props = {}) {
  // A client of its own: capabilities answered for one test are not the next test's.
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { readonly children: ReactNode }) => createElement(QueryClientProvider, { client }, children);
  return renderHook(({ key, createdKey }: Props) => useOrchestratorModeState({ key, createdKey }, false), { initialProps, wrapper });
}

describe('useOrchestratorModeState (issue 4089)', () => {
  it('stays off after the first send of a new chat creates the conversation', () => {
    const { result, rerender } = mount();
    expect(result.current.enabled).toBe(true);
    act(() => result.current.binding?.onToggle());
    rerender({ key: 'orch-created', createdKey: 'orch-created' });
    expect(result.current.enabled).toBe(false);
  });

  it('is on in the next new chat, and the first chat keeps its choice', () => {
    const { result, rerender } = mount({ key: 'orch-a' });
    act(() => result.current.binding?.onToggle());
    rerender({});
    expect(result.current.enabled).toBe(true);
    rerender({ key: 'orch-a' });
    expect(result.current.enabled).toBe(false);
  });

  it('does not carry the choice of an unsent new chat into a conversation opened from the list', () => {
    const { result, rerender } = mount({ createdKey: 'orch-earlier' });
    act(() => result.current.binding?.onToggle());
    rerender({ key: 'pending:7', createdKey: 'orch-earlier' });
    expect(result.current.enabled).toBe(true);
    rerender({ key: 'orch-b', createdKey: 'orch-earlier' });
    expect(result.current.enabled).toBe(true);
  });

  it('keeps the choice of the conversation this chat created when a later new chat goes back to it', () => {
    const { result, rerender } = mount();
    rerender({ key: 'orch-back', createdKey: 'orch-back' });
    act(() => result.current.binding?.onToggle());
    rerender({ createdKey: 'orch-back' });
    expect(result.current.enabled).toBe(true);
    rerender({ key: 'orch-back', createdKey: 'orch-back' });
    expect(result.current.enabled).toBe(false);
  });

  it('is absent on the agents page', () => {
    const { result } = renderHook(() => useOrchestratorModeState({ key: undefined }, true));
    expect(result.current).toEqual({ enabled: undefined, binding: undefined });
  });

  it.each(['platform_forbidden', 'project_off', 'nothing_to_find'] as const)('has no badge and sends a plain chat when the server says %s', async (reason) => {
    capabilities = { chat_discovery: { available: false, reason } };
    const { result } = mount({ key: 'orch-off' });
    await waitFor(() => expect(result.current.binding).toBeUndefined());
    expect(result.current.enabled).toBe(false);
  });

  it('keeps the badge while the server has not answered, and when it says nothing about Auto-discovery', async () => {
    const { result } = mount({ key: 'orch-silent' });
    expect(result.current.binding).toBeDefined();
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(result.current.binding).toBeDefined();
    expect(result.current.enabled).toBe(true);
  });
});
