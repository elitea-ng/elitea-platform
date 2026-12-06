/**
 * Reopen the stream of a turn that was in flight when this conversation was
 * loaded (#6654). One attempt per conversation and execution: the transport
 * replays the whole durable log, so a second attempt would only repeat it.
 *
 * No attempt is made until `ready` (the chat's project is resolved): the
 * transcript can arrive before the project does, and an attempt then was
 * refused AND counted, which left the answer streaming forever with no
 * stream behind it. A refusal once ready (the transport owns a run) is
 * counted, as before, so a finished row is never replayed again.
 */
import { useEffect, useMemo, useRef } from 'react';

import { findReattachableTurn } from '@/features/chat-messages';
import type { ChatMessage, ReattachableTurn } from '@/features/chat-messages';

export interface UseReattachSeededTurnParams {
  readonly messages: readonly ChatMessage[];
  readonly conversationUuid: string | undefined;
  readonly reattach: (turn: ReattachableTurn) => boolean;
  /** The transport can open a stream: the chat's project is resolved. */
  readonly ready: boolean;
  /** The reattach opened the stream (steering reads the answer's list again, contract 1.27). */
  readonly onReattached?: (() => void) | undefined;
}

export function useReattachSeededTurn({ messages, conversationUuid, reattach, ready, onReattached }: UseReattachSeededTurnParams): void {
  const onReattachedRef = useRef(onReattached);
  onReattachedRef.current = onReattached;
  const attempted = useRef<Set<string>>(new Set());
  const turn = useMemo(() => findReattachableTurn(messages), [messages]);
  const executionId = turn?.executionId;
  const messageId = turn?.messageId;
  const questionId = turn?.questionId;

  useEffect(() => {
    if (!ready || conversationUuid === undefined || executionId === undefined || messageId === undefined) return;
    const key = `${conversationUuid}:${executionId}`;
    if (attempted.current.has(key)) return;
    attempted.current.add(key);
    if (reattach({ executionId, messageId, ...(questionId !== undefined ? { questionId } : {}) })) onReattachedRef.current?.();
  }, [ready, conversationUuid, executionId, messageId, questionId, reattach]);
}
