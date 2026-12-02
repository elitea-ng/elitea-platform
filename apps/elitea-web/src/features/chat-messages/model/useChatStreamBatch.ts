import { useCallback, useEffect, useRef } from 'react';

import type { ChatStreamContext } from '../lib/chatStreamReducer';
import { applyQueuedChatBatch, type QueuedChatStreamFrame } from '../lib/chatStreamBatch';
import type { UseChatStreamTransportParams } from './useChatStreamTransport.types';

export interface ChatStreamBatchController {
  readonly enqueue: (entry: QueuedChatStreamFrame) => void;
  readonly flush: () => void;
  readonly cancel: () => void;
}

/**
 * Coalesces high-frequency SSE delta frames into a single `setChatHistory`
 * commit per `requestAnimationFrame`, while letting lifecycle, pause, error,
 * and terminal handlers flush synchronously or cancel cleanly on detach.
 */
export function useChatStreamBatch(
  setChatHistory: UseChatStreamTransportParams['setChatHistory'],
  contextRef: { readonly current: ChatStreamContext | undefined },
): ChatStreamBatchController {
  const pendingRef = useRef<QueuedChatStreamFrame[]>([]);
  const rafIdRef = useRef<number | undefined>(undefined);

  const cancel = useCallback(() => {
    if (rafIdRef.current !== undefined && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(rafIdRef.current);
    }
    rafIdRef.current = undefined;
    pendingRef.current = [];
  }, []);

  const flush = useCallback(() => {
    if (rafIdRef.current !== undefined && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(rafIdRef.current);
    }
    rafIdRef.current = undefined;
    const batch = pendingRef.current;
    if (batch.length === 0) return;
    pendingRef.current = [];
    setChatHistory((prev) => applyQueuedChatBatch(prev, batch, contextRef.current ?? {}));
  }, [contextRef, setChatHistory]);

  const enqueue = useCallback(
    (entry: QueuedChatStreamFrame) => {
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
