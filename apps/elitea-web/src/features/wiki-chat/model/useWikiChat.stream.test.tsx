/**
 * The wiki chat's answer as it is written (issue 3975).
 *
 * With a project to follow, the hook takes the run's token stream from the
 * project event stream WHILE the poll keeps draining the same fragments as
 * `llm_chunk` events. Both must reach the reducer once: the stream's copy
 * when it is ahead, the poll's from where the stream stopped.
 */
import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';

import type { ChatInvocationPoll } from '../lib/framesFromChatPoll';
import { useWikiChat, type WikiChatOptions } from './useWikiChat';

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

const fragment = (text: string) => ({ data: { message: JSON.stringify({ event: 'llm_chunk', data: { text } }) } });
const frame = (seq: number, text: string) => JSON.stringify({ invocation_id: 'invocation-1', seq, text });

function harness(polls: ChatInvocationPoll[]): WikiChatOptions {
  let sequence = 0;
  return {
    invoke: () => Promise.resolve('invocation-1'),
    poll: () => Promise.resolve(polls.shift() ?? { status: 'InProgress' }),
    storage: { loadCapability: () => null, saveCapability: () => undefined },
    newId: () => `id-${(sequence += 1)}`,
    intervalMs: 20,
    streamProjectId: '00000007-0000-4000-8001-000000000000',
  };
}

describe('useWikiChat: the token stream (issue 3975)', () => {
  it('shows the stream, adds nothing twice from the poll, and lets the final answer replace it', async () => {
    const polls: ChatInvocationPoll[] = [];
    const { result } = renderHook(() => useWikiChat(harness(polls)));
    act(() => {
      result.current.send('where?');
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    expect(registry.getSources()[0]?.url).toBe('/api/v2/events/prompt_lib/00000007-0000-4000-8001-000000000000');

    act(() => {
      registry.emit('provider_token', frame(0, 'The router is '));
    });
    await waitFor(() => {
      expect(result.current.state.streamingText).toBe('The router is ');
    });
    // The poll's copy of what the stream showed, and one fragment more.
    polls.push({ status: 'InProgress', custom_events: [fragment('The router is '), fragment('in api/')] });
    await waitFor(() => {
      expect(result.current.state.streamingText).toBe('The router is in api/');
    });
    act(() => {
      registry.emit('provider_token', frame(1, 'in api/router.go.'));
    });
    await waitFor(() => {
      expect(result.current.state.streamingText).toBe('The router is in api/router.go.');
    });

    polls.push({ status: 'Completed', result: 'The router is in api/router.go.' });
    await waitFor(() => {
      expect(result.current.state.isLoading).toBe(false);
    });
    expect(result.current.state.streamingText).toBe('');
    expect(result.current.state.messages.at(-1)).toMatchObject({ role: 'assistant', content: 'The router is in api/router.go.' });
    // The turn ended: so did its subscription.
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(0);
    });
  });

  it('holds a second turn\'s first frames until its invoke answers (code review)', async () => {
    const polls: ChatInvocationPoll[] = [];
    let release: (id: string) => void = () => undefined;
    let turn = 0;
    const options: WikiChatOptions = {
      ...harness(polls),
      invoke: () => {
        turn += 1;
        if (turn === 1) return Promise.resolve('invocation-1');
        return new Promise<string>((resolve) => {
          release = resolve;
        });
      },
    };
    const { result } = renderHook(() => useWikiChat(options));
    act(() => {
      result.current.send('first?');
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    polls.push({ status: 'Completed', result: 'First.' });
    await waitFor(() => {
      expect(result.current.state.isLoading).toBe(false);
    });

    act(() => {
      result.current.send('second?');
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    // The second run's first frame beats its invoke's answer.
    act(() => {
      registry.emit('provider_token', JSON.stringify({ invocation_id: 'invocation-2', seq: 0, text: 'Second ' }));
    });
    act(() => {
      release('invocation-2');
    });
    await waitFor(() => {
      expect(result.current.state.streamingText).toBe('Second ');
    });
    act(() => {
      registry.emit('provider_token', JSON.stringify({ invocation_id: 'invocation-2', seq: 1, text: 'answer.' }));
    });
    await waitFor(() => {
      expect(result.current.state.streamingText).toBe('Second answer.');
    });
    polls.push({ status: 'Completed', result: 'Second answer.' });
    await waitFor(() => {
      expect(result.current.state.isLoading).toBe(false);
    });
  });

  it('Stop cancels the run and ends its stream: a later frame adds nothing', async () => {
    const polls: ChatInvocationPoll[] = [];
    const cancelled: string[] = [];
    const options: WikiChatOptions = {
      ...harness(polls),
      cancel: (id) => {
        cancelled.push(id);
        return Promise.resolve();
      },
    };
    const { result } = renderHook(() => useWikiChat(options));
    act(() => {
      result.current.send('where?');
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(1);
    });
    act(() => {
      registry.emit('provider_token', frame(0, 'The router '));
    });
    await waitFor(() => {
      expect(result.current.state.streamingText).toBe('The router ');
    });
    act(() => {
      result.current.stop();
      registry.emit('provider_token', frame(1, 'is in api/.'));
    });
    expect(cancelled).toEqual(['invocation-1']);
    expect(result.current.state.streamingText).toBe('The router ');
    polls.push({ status: 'Error', result: 'Invocation cancelled' });
    await waitFor(() => {
      expect(result.current.state.isLoading).toBe(false);
    });
    await waitFor(() => {
      expect(registry.getOpen()).toHaveLength(0);
    });
  });

  it('follows nothing without a project, and the poll alone carries the answer', async () => {
    const polls: ChatInvocationPoll[] = [{ status: 'InProgress', custom_events: [fragment('Polled.')] }];
    const { streamProjectId: _ignored, ...options } = harness(polls);
    const { result } = renderHook(() => useWikiChat(options));
    act(() => {
      result.current.send('where?');
    });
    await waitFor(() => {
      expect(result.current.state.streamingText).toBe('Polled.');
    });
    expect(registry.getSources()).toHaveLength(0);
    polls.push({ status: 'Completed', result: 'Polled.' });
    await waitFor(() => {
      expect(result.current.state.isLoading).toBe(false);
    });
  });
});
