import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';

import { useProviderTokenStream } from './useProviderTokenStream';

const globals = globalThis as unknown as Record<string, unknown>;
let registry: TestEventSourceRegistry;

beforeEach(() => {
  registry = installTestEventSource();
  globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public-1' };
  resetConfigForTests();
});

afterEach(() => {
  registry.restore();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
});

const token = (id: string, seq: number, text: string): string => JSON.stringify({ invocation_id: id, seq, text });

interface Props {
  readonly active: boolean;
  readonly id: string | null;
}

describe('useProviderTokenStream (issue 3975)', () => {
  it('follows the project stream only while the run is active, and closes it when the run ends', async () => {
    const onToken = vi.fn();
    const { rerender } = renderHook<void, Props>(({ active, id }: Props) => useProviderTokenStream('00000007-0000-4000-8001-000000000000', active, id, { onToken }), {
      initialProps: { active: false, id: null },
    });
    expect(registry.getSources()).toHaveLength(0);
    rerender({ active: true, id: null });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    expect(registry.getSources()[0]?.url).toBe('/api/v2/events/prompt_lib/00000007-0000-4000-8001-000000000000');
    rerender({ active: false, id: null });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(0);
    });
    expect(registry.getSources()[0]?.closed).toBe(true);
  });

  it('holds the frames that arrive before the id, replays its own and drops any other run', async () => {
    const onToken = vi.fn();
    const onEnd = vi.fn();
    const { rerender } = renderHook<void, Props>(({ active, id }: Props) => useProviderTokenStream('7', active, id, { onToken, onEnd }), {
      initialProps: { active: true, id: null },
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    act(() => {
      registry.emit('provider_token', token('invocation_a', 0, 'Refunds '));
      registry.emit('provider_token', token('invocation_other', 0, 'not mine'));
      registry.emit('provider_token', 'not json');
    });
    expect(onToken).not.toHaveBeenCalled();
    rerender({ active: true, id: 'invocation_a' });
    await waitFor(() => {
      expect(onToken).toHaveBeenCalledWith(0, 'Refunds ');
    });
    act(() => {
      registry.emit('provider_token', token('invocation_a', 1, 'live in billing.'));
      registry.emit('provider_token', token('invocation_other', 1, 'still not mine'));
      registry.emit(
        'provider_token_end',
        JSON.stringify({ invocation_id: 'invocation_a', seq: 2, status: 'Completed', complete: true, tokens_in: 30, tokens_out: 6, duration_ms: 900 }),
      );
    });
    expect(onToken.mock.calls).toEqual([
      [0, 'Refunds '],
      [1, 'live in billing.'],
    ]);
    expect(onEnd).toHaveBeenCalledWith({ status: 'Completed', complete: true, tokensIn: 30, tokensOut: 6, durationMs: 900 });
  });

  it('opens nothing without a project', () => {
    renderHook(() => useProviderTokenStream(null, true, 'invocation_a', { onToken: vi.fn() }));
    expect(registry.getSources()).toHaveLength(0);
  });
});
