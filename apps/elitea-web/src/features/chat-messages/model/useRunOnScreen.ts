/**
 * Whether the transport's run belongs to the transcript on screen (issue 3556).
 *
 * An unknown conversation on screen (`undefined`) is two things: the new chat
 * the run is creating, whose route names it only after the first send, and
 * the next conversation while its details load. The run's frames belong to
 * the first and not the second. They are told apart by whether the run's own
 * conversation was ever on screen: once it was, `undefined` means the reader
 * left it (after "Forked from", the fork's continuation streamed into the
 * source chat through that gap).
 */
import { useCallback, useRef, type RefObject } from 'react';

export interface RunOnScreen {
  /** The run's conversation has been on screen. */
  readonly shownRef: RefObject<boolean>;
  /** The run's frames belong to the transcript on screen: its conversation, or the new chat it is creating. */
  readonly onScreen: () => boolean;
  /** A switch on screen leaves the run: another conversation, or one still loading after the run's was shown. */
  readonly left: (conversationUuid: string | undefined) => boolean;
}

export function useRunOnScreen(
  conversationUuid: string | undefined,
  ownerRef: RefObject<string | undefined>,
  activeConversationRef: RefObject<string | undefined>,
): RunOnScreen {
  const shownRef = useRef(false);
  if (ownerRef.current !== undefined && conversationUuid === ownerRef.current) shownRef.current = true;
  const onScreen = useCallback((): boolean => {
    const active = activeConversationRef.current;
    return active === undefined ? !shownRef.current : active === ownerRef.current;
  }, [activeConversationRef, ownerRef]);
  const left = useCallback((current: string | undefined): boolean => {
    const owner = ownerRef.current;
    if (owner === undefined || owner === current) return false;
    return current !== undefined || shownRef.current;
  }, [ownerRef]);
  return { shownRef, onScreen, left };
}
