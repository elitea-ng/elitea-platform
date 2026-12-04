import { useCallback, useEffect, useRef } from 'react';

import type { ChatStreamContext } from '../lib/chatStreamReducer';
import { applyQueuedChatBatch, type QueuedChatStreamFrame } from '../lib/chatStreamBatch';
import type { UseChatStreamTransportParams } from './useChatStreamTransport.types';

export interface ChatStreamBatchController {
  readonly enqueue: (entry: QueuedChatStreamFrame, ownerConversationUuid: string | undefined) => void;
  readonly flush: () => void;
  readonly cancel: () => void;
}

/**
 * Coalesces high-frequency SSE delta frames into a single `setChatHistory`
 * commit per `requestAnimationFrame`, while letting lifecycle, pause, error,
 * and terminal handlers flush synchronously or cancel cleanly on detach.
 *
 * Cross-conversation guard (#328): every batch records `ownerConversationUuid`
 * at enqueue time and verifies both `ownerRef.current` and
 * `activeConversationRef.current` before committing so a `rAF` firing between
 * a conversation-switch render and passive `useEffect` cleanup can never leak
 * deltas into the newly visible conversation.
 */
export function useChatStreamBatch(
  setChatHistory: UseChatStreamTransportParams['setChatHistory'],
  contextRef: { readonly current: ChatStreamContext | undefined },
  ownerRef: { readonly current: string | undefined },
  activeConversationRef: { readonly current: string | undefined },
): ChatStreamBatchController {
  const pendingRef = useRef<QueuedChatStreamFrame[]>([]);
  const batchOwnerRef = useRef<string | undefined>(undefined);
  const rafIdRef = useRef<number | undefined>(undefined);

  const cancel = useCallback(() => {
    if (rafIdRef.current !== undefined && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(rafIdRef.current);
    }
    rafIdRef.current = undefined;
    pendingRef.current = [];
    batchOwnerRef.current = undefined;
  }, []);

  const flush = useCallback(() => {
    if (rafIdRef.current !== undefined && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(rafIdRef.current);
    }
    rafIdRef.current = undefined;
    const batch = pendingRef.current;
    const batchOwner = batchOwnerRef.current;
    pendingRef.current = [];
    batchOwnerRef.current = undefined;
    if (batch.length === 0) return;
    if (batchOwner !== ownerRef.current) return;
    if (activeConversationRef.current !== undefined && batchOwner !== activeConversationRef.current) {
      return;
    }
    setChatHistory((prev) => applyQueuedChatBatch(prev, batch, contextRef.current ?? {}));
  }, [activeConversationRef, contextRef, ownerRef, setChatHistory]);

  const enqueue = useCallback(
    (entry: QueuedChatStreamFrame, ownerConversationUuid: string | undefined) => {
      if (pendingRef.current.length > 0 && batchOwnerRef.current !== ownerConversationUuid) {
        pendingRef.current = [];
      }
      batchOwnerRef.current = ownerConversationUuid;
      pendingRef.current.push(entry);
      if (typeof requestAnimationFrame !== 'function') {
        flush();
        return;
      }
      if (rafIdRef.current === undefined) {
        rafIdRef.current = requestAnimationFrame(flush);
      }
    },
    [flush],
  );

  useEffect(() => () => cancel(), [cancel]);

  return { enqueue, flush, cancel };
}
