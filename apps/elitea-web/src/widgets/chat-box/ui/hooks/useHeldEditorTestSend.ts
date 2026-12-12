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
 * The hold covers the SETUP window only: from the first interaction until
 * Send first opens on the new conversation (the create, then the agent's
 * details read). After that the composer's own rules apply again, so an Enter
 * during an upload or while a message is being sent is not held.
 *
 * - A second Enter during setup holds the same send, not a second one.
 * - Any edit of the text releases the hold: what is sent is only ever what the
 *   user pressed Enter on.
 * - A create that fails, or a setup that ends without a conversation,
 *   releases the hold: the text stays in the box and the pane's own "Could not
 *   start a chat" notice says why.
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
  /** Its create is in flight, or the composer is loading what a send needs (`isComposerLoading`). */
  readonly isStarting: boolean;
  readonly disabledSend: boolean;
  readonly input: RefObject<DraftInput | null>;
  /** The composer's own key handler (mention and slash navigation), which runs first. */
  readonly onNormalKeyDown: KeyHandler;
}

export interface HeldEditorTestSend {
  readonly onNormalKeyDown: KeyHandler;
  /** Call on every edit of the text: an edit releases the hold. */
  readonly onEdit: () => void;
}

function isPlainEnter(event: KeyboardEvent<HTMLDivElement>): boolean {
  return event.key === 'Enter' && !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.altKey;
}

/** Where the setup stands: Send is open on a conversation, or a setup is in flight that may still open it. */
function phaseOf(isReady: boolean, isStarting: boolean, disabledSend: boolean): 'open' | 'pending' | 'idle' {
  if (isReady && !isStarting && !disabledSend) return 'open';
  return isReady || isStarting ? 'pending' : 'idle';
}

/** Whether this key press is an Enter the hold takes over. */
function shouldHold(event: KeyboardEvent<HTMLDivElement>, active: boolean, phase: string, text: string): boolean {
  if (!active || event.defaultPrevented || !isPlainEnter(event)) return false;
  // Nothing in flight could ever open Send ('idle'): holding would only wait forever.
  return phase === 'pending' && text.trim() !== '';
}

/** The composer's key handler, with the held first send folded in. */
export function useHeldEditorTestSend({ enabled, isReady, isStarting, disabledSend, input, onNormalKeyDown }: UseHeldEditorTestSendParams): HeldEditorTestSend {
  const held = useRef<string | null>(null);
  const wasStarting = useRef(isStarting);
  // True until Send first opens on a conversation: the setup window the hold is for.
  const settingUp = useRef(true);
  const phase = phaseOf(isReady, isStarting, disabledSend);

  useEffect(() => {
    const failed = wasStarting.current && !isStarting && !isReady;
    wasStarting.current = isStarting;
    if (!isReady) settingUp.current = true;
    if (phase === 'open') settingUp.current = false;
    const text = held.current;
    if (text === null || (phase !== 'open' && !failed)) return;
    held.current = null;
    // A failed create keeps the text; an open Send sends it only if it is still what Enter was pressed on.
    if (phase === 'open' && input.current?.getInputContent() === text) input.current.sendQuestion();
  }, [phase, isReady, isStarting, input]);

  const onKeyDown = useCallback(
    (event: KeyboardEvent<HTMLDivElement>) => {
      onNormalKeyDown(event);
      const text = input.current?.getInputContent() ?? '';
      if (!shouldHold(event, enabled && settingUp.current, phase, text)) return;
      held.current = text;
      event.preventDefault();
    },
    [enabled, phase, input, onNormalKeyDown],
  );

  const onEdit = useCallback(() => {
    held.current = null;
  }, []);

  return { onNormalKeyDown: onKeyDown, onEdit };
}

/** Files staged before the attachments gate closed are dropped when it closes (issue 3506), as the legacy editor chat did. */
export function useClearAttachmentsWhenGated(gated: boolean, clear: () => void): void {
  useEffect(() => {
    if (gated) clear();
  }, [gated, clear]);
}

