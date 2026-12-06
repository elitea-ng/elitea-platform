import { renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { ChatMessage } from '@/features/chat-messages';

import { useReattachSeededTurn } from './useReattachSeededTurn';

const AT = '2026-10-03T00:00:00.000Z';
const question: ChatMessage = { id: 'q1', role: 'user', name: 'Alice', content: 'hi', createdAt: AT };
const inFlight: ChatMessage = {
  id: 'a1', role: 'assistant', name: 'Agent', content: '...', createdAt: AT,
  isStreaming: true, isLoading: true, taskId: 'exec-1', questionId: 'q1',
};

describe('useReattachSeededTurn (#6654)', () => {
  it('reattaches a seeded in-flight turn once per conversation and execution', () => {
    const reattach = vi.fn(() => true);
    const { rerender } = renderHook((props: { messages: readonly ChatMessage[] }) => useReattachSeededTurn({
      messages: props.messages, conversationUuid: 'uuid-1', reattach,
    }), { initialProps: { messages: [question, inFlight] } });

    expect(reattach).toHaveBeenCalledExactlyOnceWith({ executionId: 'exec-1', messageId: 'a1', questionId: 'q1' });
    rerender({ messages: [question, { ...inFlight, content: '' }] });
    expect(reattach).toHaveBeenCalledTimes(1);
  });

  it('does nothing for a settled transcript or an unsaved chat', () => {
    const reattach = vi.fn(() => true);
    renderHook(() => useReattachSeededTurn({ messages: [question, { ...inFlight, isStreaming: false }], conversationUuid: 'uuid-1', reattach }));
    renderHook(() => useReattachSeededTurn({ messages: [question, inFlight], conversationUuid: undefined, reattach }));
    expect(reattach).not.toHaveBeenCalled();
  });

  it('tells steering (contract 1.27) only when the reattach opened the stream', () => {
    const onReattached = vi.fn();
    renderHook(() => useReattachSeededTurn({ messages: [question, inFlight], conversationUuid: 'uuid-1', reattach: () => false, onReattached }));
    expect(onReattached).not.toHaveBeenCalled();
    renderHook(() => useReattachSeededTurn({ messages: [question, inFlight], conversationUuid: 'uuid-2', reattach: () => true, onReattached }));
    expect(onReattached).toHaveBeenCalledTimes(1);
  });

  it('tries again when a refused attempt\'s inputs become ready (the transcript before the project)', () => {
    // Before the project resolves the transport refuses; a new reattach
    // (built once the project is known) must still open the stream.
    const refused = vi.fn(() => false);
    const opened = vi.fn(() => true);
    const onReattached = vi.fn();
    const { rerender } = renderHook((props: { reattach: () => boolean }) => useReattachSeededTurn({
      messages: [question, inFlight], conversationUuid: 'uuid-1', reattach: props.reattach, onReattached,
    }), { initialProps: { reattach: refused } });
    expect(refused).toHaveBeenCalledTimes(1);
    expect(onReattached).not.toHaveBeenCalled();

    rerender({ reattach: opened });
    expect(opened).toHaveBeenCalledExactlyOnceWith({ executionId: 'exec-1', messageId: 'a1', questionId: 'q1' });
    expect(onReattached).toHaveBeenCalledTimes(1);

    // Opened once: no second attempt.
    rerender({ reattach: vi.fn(() => true) });
    expect(onReattached).toHaveBeenCalledTimes(1);
  });
});
