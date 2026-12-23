/**
 * Gives a message that Main refused for its skills back to the composer, to edit and send again (#4090). The `~skill`
 * picks are part of the text; the attachments go back beside it.
 */
import { useCallback } from 'react';
import type { RefObject } from 'react';
import { flushSync } from 'react-dom';

import { useStableRef } from './useStableRef';

interface ComposerInput {
  setValue?: (value: string) => void;
  getInputContent?: () => string;
}

/** Called as a message is sent; the function it answers puts that message back. */
export type HoldSentMessage = (question: string, files: readonly File[], attach: (files: readonly File[]) => void) => () => void;

/**
 * The message is not put back over text typed since, or into the composer of another conversation: the question's
 * bubble still holds it in the conversation it was sent from.
 */
export function useRefusedMessage(chatInputRef: RefObject<ComposerInput | null>, conversationUuid: string | undefined): HoldSentMessage {
  const conversationRef = useStableRef(conversationUuid);
  return useCallback((question, files, attach) => {
    const sentFrom = conversationRef.current;
    return () => {
      const input = chatInputRef.current;
      if (conversationRef.current !== sentFrom || !input || input.getInputContent?.().trim()) return;
      // Rendered at once: a chat this send created carries the composer's text to its own draft right after.
      flushSync(() => input.setValue?.(question));
      if (files.length > 0) attach(files);
    };
  }, [chatInputRef, conversationRef]);
}
