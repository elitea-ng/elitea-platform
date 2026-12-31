import { useCallback, useState } from 'react';

import type { StreamErrorInfo } from '@/features/chat-messages/model/useChatStreamTransport.types';

/** What the chat shows about its stream: nothing, a lost connection being retried, or one message the run's rows do not carry. */
export interface ChatStreamNotice {
  readonly lost: boolean;
  /** A reason that is not a row of the conversation (a failed Stop, a history that could not be refreshed). */
  readonly message: string | undefined;
  readonly onConnectionChange: (lost: boolean) => void;
  readonly onStreamError: (reason: string, info?: StreamErrorInfo) => void;
  readonly dismiss: () => void;
}

/**
 * The state behind the notice of `ChatStreamNotice.tsx`. The long outage
 * (`onConnectionChange`) has its own state, with a Retry button; a reason the
 * run already recorded in the conversation, or the outage's own text, is not
 * shown a second time.
 */
export function useChatStreamNotice(): ChatStreamNotice {
  const [lost, setLost] = useState(false);
  const [message, setMessage] = useState<string | undefined>(undefined);
  const onConnectionChange = useCallback((next: boolean) => setLost(next), []);
  const onStreamError = useCallback((reason: string, info?: StreamErrorInfo) => {
    // A recorded reason is already a row; the outage's text is the lost state itself.
    if (info !== undefined) return;
    setMessage(reason);
  }, []);
  const dismiss = useCallback(() => setMessage(undefined), []);
  return { lost, message, onConnectionChange, onStreamError, dismiss };
}
