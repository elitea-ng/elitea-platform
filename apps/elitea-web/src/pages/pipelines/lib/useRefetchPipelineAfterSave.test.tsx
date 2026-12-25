import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook } from '@testing-library/react';
import type { ReactNode } from 'react';
import { describe, expect, it } from 'vitest';

import { getValidateApplicationVersionQueryKey } from '@/shared/api/generated/applications/applications';

import { useRefetchPipelineAfterSave } from './useRefetchPipelineAfterSave';

describe('useRefetchPipelineAfterSave (issue 4245)', () => {
  it('asks the version validator again when a save succeeds, for any version', () => {
    const client = new QueryClient();
    const key = getValidateApplicationVersionQueryKey('00000007-0000-4000-8001-000000000000', '00000003-0000-4000-8001-000000000000', '0000000c-0000-4000-8001-000000000000');
    const other = getValidateApplicationVersionQueryKey('00000007-0000-4000-8001-000000000000', '00000004-0000-4000-8001-000000000000', '0000000c-0000-4000-8001-000000000000');
    client.setQueryData(key, { status: 200 });
    client.setQueryData(other, { status: 200 });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const { rerender } = renderHook(
      ({ saving }: { saving: boolean }) => useRefetchPipelineAfterSave(saving, undefined, '00000007-0000-4000-8001-000000000000', '00000003-0000-4000-8001-000000000000', undefined),
      { wrapper, initialProps: { saving: true } },
    );
    expect(client.getQueryState(key)?.isInvalidated).toBe(false);
    rerender({ saving: false });
    expect(client.getQueryState(key)?.isInvalidated).toBe(true);
    expect(client.getQueryState(other)?.isInvalidated).toBe(false);
  });

  it('leaves the validator alone when the save failed', () => {
    const client = new QueryClient();
    const key = getValidateApplicationVersionQueryKey('00000007-0000-4000-8001-000000000000', '00000003-0000-4000-8001-000000000000', '0000000c-0000-4000-8001-000000000000');
    client.setQueryData(key, { status: 200 });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const { rerender } = renderHook(
      ({ saving }: { saving: boolean }) => useRefetchPipelineAfterSave(saving, new Error('x'), '00000007-0000-4000-8001-000000000000', '00000003-0000-4000-8001-000000000000', undefined),
      { wrapper, initialProps: { saving: true } },
    );
    rerender({ saving: false });
    expect(client.getQueryState(key)?.isInvalidated).toBe(false);
  });
});
