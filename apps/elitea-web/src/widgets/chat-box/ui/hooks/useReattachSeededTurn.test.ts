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
      messages: props.messages, conversationUuid: 'uuid-1', reattach, ready: true,
    }), { initialProps: { messages: [question, inFlight] } });

    expect(reattach).toHaveBeenCalledExactlyOnceWith({ executionId: 'exec-1', messageId: 'a1', questionId: 'q1' });
    rerender({ messages: [question, { ...inFlight, content: '' }] });
    expect(reattach).toHaveBeenCalledTimes(1);
  });

  it('does nothing for a settled transcript or an unsaved chat', () => {
    const reattach = vi.fn(() => true);
    renderHook(() => useReattachSeededTurn({ messages: [question, { ...inFlight, isStreaming: false }], conversationUuid: 'uuid-1', reattach, ready: true }));
    renderHook(() => useReattachSeededTurn({ messages: [question, inFlight], conversationUuid: undefined, reattach, ready: true }));
    expect(reattach).not.toHaveBeenCalled();
  });

  it('tells steering (contract 1.27) only when the reattach opened the stream', () => {
    const onReattached = vi.fn();
    renderHook(() => useReattachSeededTurn({ messages: [question, inFlight], conversationUuid: 'uuid-1', reattach: () => false, ready: true, onReattached }));
    expect(onReattached).not.toHaveBeenCalled();
    renderHook(() => useReattachSeededTurn({ messages: [question, inFlight], conversationUuid: 'uuid-2', reattach: () => true, ready: true, onReattached }));
    expect(onReattached).toHaveBeenCalledTimes(1);
  });

  it('waits for the project before attempting (the transcript before the project)', () => {
    // The fixture race of issue 2423: the transcript is there, the project
    // is not. Nothing is attempted (so nothing is counted) until it is.
    const reattach = vi.fn(() => true);
    const onReattached = vi.fn();
    const { rerender } = renderHook((props: { ready: boolean }) => useReattachSeededTurn({
      messages: [question, inFlight], conversationUuid: 'uuid-1', reattach, ready: props.ready, onReattached,
    }), { initialProps: { ready: false } });
    expect(reattach).not.toHaveBeenCalled();

    rerender({ ready: true });
    expect(reattach).toHaveBeenCalledExactlyOnceWith({ executionId: 'exec-1', messageId: 'a1', questionId: 'q1' });
    expect(onReattached).toHaveBeenCalledTimes(1);
  });

  it('counts a refusal once ready, so a finished row is never replayed', () => {
    // A refusal once the project is resolved (the transport owns the run)
    // is final: a later reattach, even one that would open, is not called.
    const refused = vi.fn(() => false);
    const later = vi.fn(() => true);
    const { rerender } = renderHook((props: { reattach: () => boolean }) => useReattachSeededTurn({
      messages: [question, inFlight], conversationUuid: 'uuid-1', reattach: props.reattach, ready: true,
    }), { initialProps: { reattach: refused } });
    rerender({ reattach: refused });
    rerender({ reattach: later });
    expect(refused).toHaveBeenCalledTimes(1);
    expect(later).not.toHaveBeenCalled();
  });

  it('a settled refused turn is not reattached and its notice stays', () => {
    // A reattach replays into a reset row (no notice, streaming again). A
    // turn whose stream already ended with a refusal has nothing to replay:
    // neither the stream that settled it nor a later mount may reattach it.
    const refusedTurn: ChatMessage = {
      ...inFlight, content: '', isStreaming: false, isLoading: false, exception: 'refused',
      blockedNotice: { kind: 'guardrail', stage: 'input' } as ChatMessage['blockedNotice'],
    };
    const reattach = vi.fn(() => true);
    const { rerender } = renderHook((props: { messages: readonly ChatMessage[]; ready: boolean }) => useReattachSeededTurn({
      messages: props.messages, conversationUuid: 'uuid-1', reattach, ready: props.ready,
    }), { initialProps: { messages: [question, inFlight], ready: true } });
    expect(reattach).toHaveBeenCalledTimes(1);

    const settledHistory = [question, refusedTurn];
    rerender({ messages: settledHistory, ready: false });
    rerender({ messages: settledHistory, ready: true });
    expect(reattach).toHaveBeenCalledTimes(1);
    expect(settledHistory[1]).toBe(refusedTurn);
    expect(settledHistory[1]?.blockedNotice).toBeDefined();

    const fresh = vi.fn(() => true);
    renderHook(() => useReattachSeededTurn({ messages: settledHistory, conversationUuid: 'uuid-2', reattach: fresh, ready: true }));
    expect(fresh).not.toHaveBeenCalled();
  });
});
