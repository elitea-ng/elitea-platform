/**
 * Holds a "New chat" click's ask to start from the project's default chat template (issue 4237), and the names the
 * template left out.
 *
 * `arm` runs with the click (`useCreateChatReset`'s `onReset`). The chat box answers through the request: `consume`
 * forgets the ask once it has looked at the templates, so landing on `/chat` again later does not apply a template;
 * `onSkipped` says which participants this person may not use or that could not be added (the chat opened without
 * them).
 */
import type { NewChatTemplateRequest } from '@/shared/lib/createdParticipantChannel';
import { useCallback, useMemo, useState } from 'react';


export interface NewChatTemplate {
  readonly request: NewChatTemplateRequest | undefined;
  readonly arm: () => void;
  readonly skipped: readonly string[];
  readonly dismiss: () => void;
}

const NONE: readonly string[] = [];

export function useNewChatTemplate(): NewChatTemplate {
  const [armed, setArmed] = useState(false);
  const [skipped, setSkipped] = useState<readonly string[]>(NONE);
  const arm = useCallback(() => {
    setSkipped(NONE);
    setArmed(true);
  }, []);
  const consume = useCallback(() => { setArmed(false); }, []);
  const dismiss = useCallback(() => { setSkipped(NONE); }, []);
  const request = useMemo<NewChatTemplateRequest | undefined>(() => (armed ? { consume, onSkipped: setSkipped } : undefined), [armed, consume]);
  return { request, arm, skipped, dismiss };
}
