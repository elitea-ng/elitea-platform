/**
 * Reopen the stream of a turn that was in flight when this conversation was
 * loaded (#6654). One successful attempt per conversation and execution: the
 * transport replays the whole durable log, so a second one would only repeat
 * it.
 *
 * An attempt the transport refuses (the project is not resolved yet, or the
 * transport still owns a run) is not counted: the transcript can arrive
 * before the project does, and counting that refusal left the answer
 * streaming forever with no stream behind it. The effect runs again when
 * `reattach` changes, which it does once its inputs are ready.
 */
import { useEffect, useMemo, useRef } from 'react';

import { findReattachableTurn } from '@/features/chat-messages';
import type { ChatMessage, ReattachableTurn } from '@/features/chat-messages';

export interface UseReattachSeededTurnParams {
  readonly messages: readonly ChatMessage[];
  readonly conversationUuid: string | undefined;
  readonly reattach: (turn: ReattachableTurn) => boolean;
  /** The reattach opened the stream (steering reads the answer's list again, contract 1.27). */
  readonly onReattached?: (() => void) | undefined;
}

export function useReattachSeededTurn({ messages, conversationUuid, reattach, onReattached }: UseReattachSeededTurnParams): void {
  const onReattachedRef = useRef(onReattached);
  onReattachedRef.current = onReattached;
  const attempted = useRef<Set<string>>(new Set());
  const turn = useMemo(() => findReattachableTurn(messages), [messages]);
  const executionId = turn?.executionId;
  const messageId = turn?.messageId;
  const questionId = turn?.questionId;

  useEffect(() => {
    if (conversationUuid === undefined || executionId === undefined || messageId === undefined) return;
    const key = `${conversationUuid}:${executionId}`;
    if (attempted.current.has(key)) return;
    if (!reattach({ executionId, messageId, ...(questionId !== undefined ? { questionId } : {}) })) return;
    attempted.current.add(key);
    onReattachedRef.current?.();
  }, [conversationUuid, executionId, messageId, questionId, reattach]);
}
