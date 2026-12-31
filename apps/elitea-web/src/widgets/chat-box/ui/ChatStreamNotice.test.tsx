/**
 * The stream notice of the chat (ADR-0076 S7a, #4861): the lost-connection
 * state with its Retry, and the reasons the run's rows do not carry.
 */
import { act, render, renderHook, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { ChatStreamNotice } from './ChatStreamNotice';
import { useChatStreamNotice } from './hooks/useChatStreamNotice';

describe('useChatStreamNotice', () => {
  it('follows the lost and restored state of the connection', () => {
    const { result } = renderHook(() => useChatStreamNotice());
    expect(result.current.lost).toBe(false);
    act(() => result.current.onConnectionChange(true));
    expect(result.current.lost).toBe(true);
    act(() => result.current.onConnectionChange(false));
    expect(result.current.lost).toBe(false);
  });

  it('keeps a reason nobody else shows, and drops the two that are shown already', () => {
    const { result } = renderHook(() => useChatStreamNotice());
    act(() => result.current.onStreamError('The run failed.', { recorded: true }));
    act(() => result.current.onStreamError('Connection interrupted.', { recorded: false }));
    expect(result.current.message).toBeUndefined();
    act(() => result.current.onStreamError('The stop request could not be confirmed.'));
    expect(result.current.message).toBe('The stop request could not be confirmed.');
    act(() => result.current.dismiss());
    expect(result.current.message).toBeUndefined();
  });
});

function notice(overrides: Partial<ReturnType<typeof useChatStreamNotice>> = {}): ReturnType<typeof useChatStreamNotice> {
  return { lost: false, message: undefined, onConnectionChange: () => undefined, onStreamError: () => undefined, dismiss: () => undefined, ...overrides };
}

describe('ChatStreamNotice', () => {
  it('shows nothing while the connection works', () => {
    render(<ChatStreamNotice notice={notice()} streaming onRetry={() => undefined} />);
    expect(screen.queryByTestId('chat-stream-lost-notice')).toBeNull();
    expect(screen.queryByTestId('chat-stream-retry')).toBeNull();
  });

  it('shows the lost state with a Retry that reopens the stream, and Stop stays out of its way', async () => {
    const onRetry = vi.fn();
    render(<ChatStreamNotice notice={notice({ lost: true })} streaming onRetry={onRetry} />);
    expect(screen.getByText('Connection interrupted. Reconnecting to the existing run.')).toBeTruthy();
    await userEvent.click(screen.getByTestId('chat-stream-retry'));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it('hides a lost state once nothing is streaming any more', () => {
    render(<ChatStreamNotice notice={notice({ lost: true })} streaming={false} onRetry={() => undefined} />);
    expect(screen.queryByTestId('chat-stream-retry')).toBeNull();
  });

  it('shows a reason through the error toast', () => {
    render(<ChatStreamNotice notice={notice({ message: 'The stop request could not be confirmed.' })} streaming onRetry={() => undefined} />);
    expect(screen.getByText('The stop request could not be confirmed.')).toBeTruthy();
  });
});
