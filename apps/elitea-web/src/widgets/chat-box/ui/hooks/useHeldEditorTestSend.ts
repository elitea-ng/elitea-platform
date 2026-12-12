/**
 * The agent test chat's first send (issue 3568).
 *
 * The agent test pane creates its conversation on the first interaction, so
 * an Enter pressed while that create is in flight met a closed Send: the
 * composer's guard (`useUserInputSendQuestion`) dropped it without a word and
 * the text stayed in the box. With `holdSendWhileStarting` the press is HELD
 * instead, at the key handler, before that guard, and the text is sent once
 * the conversation exists and Send opens, exactly once.
 *
 * - A second Enter during the same setup holds the same send, not a second one.
 * - A create that fails releases the hold: the text stays in the box and the
 *   pane's own "Could not start a chat" notice says why.
 * - The text is read from the box when it is sent, so an edit made while
 *   waiting is what goes.
 */
import type { KeyboardEvent, RefObject } from 'react';
import { useCallback, useEffect, useRef } from 'react';

interface DraftInput {
  getInputContent(): string;
  sendQuestion(): void;
}

type KeyHandler = (event: KeyboardEvent<HTMLDivElement>) => void;

export interface UseHeldEditorTestSendParams {
  readonly enabled: boolean;
  /** The conversation exists: a send can reach it. */
  readonly isReady: boolean;
  /** Its create is in flight, or the composer is still loading what the send needs (`isComposerLoading`). */
  readonly isStarting: boolean;
  readonly disabledSend: boolean;
  readonly input: RefObject<DraftInput | null>;
  /** The composer's own key handler (mention and slash navigation), which runs first. */
  readonly onNormalKeyDown: KeyHandler;
}

function isPlainEnter(event: KeyboardEvent<HTMLDivElement>): boolean {
  return event.key === 'Enter' && !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.altKey;
}

/** The composer's key handler, with the held first send folded in. */
export function useHeldEditorTestSend({ enabled, isReady, isStarting, disabledSend, input, onNormalKeyDown }: UseHeldEditorTestSendParams): KeyHandler {
  const held = useRef(false);
  const wasStarting = useRef(isStarting);

  useEffect(() => {
    const failed = wasStarting.current && !isStarting && !isReady;
    wasStarting.current = isStarting;
    if (!held.current) return;
    if (failed) {
      held.current = false;
      return;
    }
    if (!isReady || disabledSend) return;
    held.current = false;
    input.current?.sendQuestion();
  }, [isReady, isStarting, disabledSend, input]);

  return useCallback(
    (event: KeyboardEvent<HTMLDivElement>) => {
      onNormalKeyDown(event);
      // Held while there is no conversation yet, and while the one just created is still loading its agent.
      if (!enabled || (isReady && !isStarting) || event.defaultPrevented || !isPlainEnter(event)) return;
      if ((input.current?.getInputContent() ?? '').trim() === '') return;
      held.current = true;
      event.preventDefault();
    },
    [enabled, isReady, isStarting, input, onNormalKeyDown],
  );
}

/** Files staged before the attachments gate closed are dropped when it closes (issue 3506), as the legacy editor chat did. */
export function useClearAttachmentsWhenGated(gated: boolean, clear: () => void): void {
  useEffect(() => {
    if (gated) clear();
  }, [gated, clear]);
}
