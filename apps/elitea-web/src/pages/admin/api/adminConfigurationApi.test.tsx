/**
 * A Configuration save never invalidates the console capability document:
 * no section carries what the console shows since the `admin_console_areas`
 * switch was removed (ADR-0059 R4.9, issue 2623). The save still refreshes
 * the Configuration reads.
 */
import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getGetAdminConsoleDocumentQueryKey } from '@/shared/api/generated/admin/admin';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useSaveAdminConfigValues } from './adminConfigurationApi';

interface Mounted {
  readonly save: () => ReturnType<typeof useSaveAdminConfigValues>;
  readonly invalidated: () => readonly unknown[];
}

function mount(): Mounted {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const spy = vi.spyOn(queryClient, 'invalidateQueries');
  const wrapper = ({ children }: { children: ReactNode }): ReactNode => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  );
  const { result } = renderHook(() => useSaveAdminConfigValues(), { wrapper });
  return { save: () => result.current, invalidated: () => spy.mock.calls.map(([filters]) => filters?.queryKey) };
}

beforeEach(() => {
  vi.useRealTimers();
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  server.use(http.put('*/admin/plugin_config_values/administration/:section', () => HttpResponse.json({})));
});

afterEach(() => {
  resetGeneratedClient();
});

describe('useSaveAdminConfigValues and the console document', () => {
  it('leaves the console document alone when a section is saved', async () => {
    const { save, invalidated } = mount();
    await act(() => save().mutateAsync({ sectionId: 'analytics', values: { enabled: true } }));
    expect(invalidated()).not.toContainEqual(getGetAdminConsoleDocumentQueryKey());
    expect(invalidated().length).toBeGreaterThan(0);
  });
});
