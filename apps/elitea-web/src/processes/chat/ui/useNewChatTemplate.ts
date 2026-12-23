/**
 * Holds a "New chat" click's ask to start from the project's default chat template (issue 4237), and the names the
 * template left out.
 *
 * `arm` runs with the click (`useCreateChatReset`'s `onReset`). The chat box answers through the request: `consume`
 * forgets the ask once it has looked at the templates, so landing on `/chat` again later does not apply a template;
 * `onSkipped` says which participants this person may not use or that could not be added (the chat opened without
 * them).
 *
 * A click belongs to the project it was made in: when the selected project changes before the chat box has looked at
 * the templates, the ask is void, so the other project's default template is never applied to a chat nobody asked for.
 */
import type { NewChatTemplateRequest } from '@/shared/lib/createdParticipantChannel';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';


export interface NewChatTemplate {
  readonly request: NewChatTemplateRequest | undefined;
  readonly arm: () => void;
  readonly skipped: readonly string[];
  readonly dismiss: () => void;
}

const NONE: readonly string[] = [];

/** The ask of one click: the project that was selected when it was made (`null` while none was). */
interface Armed {
  readonly project: string | null;
}

export function useNewChatTemplate(projectId?: string | number): NewChatTemplate {
  const project = projectId === undefined ? null : String(projectId);
  const projectNow = useRef(project);
  useEffect(() => {
    projectNow.current = project;
  });
  const [armed, setArmed] = useState<Armed | undefined>(undefined);
  const [skipped, setSkipped] = useState<readonly string[]>(NONE);
  const arm = useCallback(() => {
    setSkipped(NONE);
    setArmed({ project: projectNow.current });
  }, []);
  const consume = useCallback(() => { setArmed(undefined); }, []);
  const dismiss = useCallback(() => { setSkipped(NONE); }, []);
  // A click made before any project was selected (a page opened on ?create=1) is for the first project that shows up;
  // one made in a project is void for good once another is selected (it does not come back with the first one).
  useEffect(() => {
    setArmed((current) => (current === undefined || current.project === project ? current : current.project === null ? { project } : undefined));
  }, [project]);
  const live = armed !== undefined && armed.project === project;
  const request = useMemo<NewChatTemplateRequest | undefined>(() => (live ? { consume, onSkipped: setSkipped } : undefined), [live, consume]);
  return { request, arm, skipped, dismiss };
}
