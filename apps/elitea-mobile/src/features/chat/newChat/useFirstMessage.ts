import { useEffect, useRef } from 'react';

import { takeFirstMessage } from '@/features/intents/intentHandoff';

/**
 * The first message of a chat made by New chat: the user's own tap on Send there put the text in
 * an in-memory hand-over (`handOffFirstMessage`), and this sends it once the conversation can
 * take it. The text is taken out of the hand-over right before the send, so a remount (Back, then
 * forward) never sends it again; a refusal gives the text back to the composer to edit or retry.
 * Nothing in a URL can start it: the hand-over id is random and only the app makes one.
 */
export function useFirstMessage({
  intent,
  ready,
  send,
  onRefused,
}: {
  intent: string | undefined;
  /** The conversation has loaded and its agent or model can answer. */
  ready: boolean;
  send: (text: string) => Promise<string | null>;
  /** The send was refused: the text goes back to the composer and the reason is shown. */
  onRefused: (text: string, problem: string) => void;
}): void {
  const started = useRef(false);
  useEffect(() => {
    if (!ready || started.current) return;
    started.current = true;
    const text = takeFirstMessage(intent);
    if (text === null) return;
    send(text)
      .then((problem) => {
        if (problem !== null) onRefused(text, problem);
      })
      .catch(() => onRefused(text, "Couldn't send your message. Try again."));
  });
}
