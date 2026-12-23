/**
 * "New chat" starts from the project's default chat template (issue 4237).
 *
 * Runs once for a "New chat" click that handed the chat box a request: reads the project's templates, and when one is
 * the default, adds its participants (`applyChatTemplate`) and opens the conversation with them. Landing on `/chat`
 * without that click, a chat made through the API, a schedule, the support assistant and a shared link carry no
 * request and are not touched. A project with no default, or a read that failed, leaves an ordinary new chat.
 */
import type { NewChatTemplateRequest } from '@/shared/lib/createdParticipantChannel';
import { useEffect, useRef, useState } from 'react';

import { conversationApi } from '@/entities/conversation';

import { useChatTemplates } from '@/entities/chat-template';
import { usePinToNewConversation } from '@/entities/conversation-skill';
import { useAddParticipantMutation } from '@/entities/participant';
import { useFetchParticipantDetails } from '@/features/chat-participants';

import { applyChatTemplate } from './applyChatTemplate';
import { startFromTemplate } from './chatTemplateDraft';
import type { CreatedConversation } from './useAddEntityParticipant.helpers';
import { useStableRef } from './useStableRef';

/** How long the apply waits for the chat box's model before it starts without one. */
const MODEL_WAIT_MS = 3000;

/** True once `MODEL_WAIT_MS` has passed since `active` became true. */
function useWaited(active: boolean): boolean {
  const [waited, setWaited] = useState(false);
  useEffect(() => {
    if (!active) return undefined;
    const timer = setTimeout(() => { setWaited(true); }, MODEL_WAIT_MS);
    return () => { clearTimeout(timer); };
  }, [active]);
  return waited;
}

export function useApplyChatTemplate(params: {
  readonly request: NewChatTemplateRequest | undefined;
  readonly projectId: string | number | undefined;
  readonly conversationId: string | number | undefined;
  readonly createConversation: () => Promise<CreatedConversation | undefined>;
  readonly onConversationCreated: (conversation: CreatedConversation) => void;
  /** The chat box has chosen its model. A conversation made before that has no model participant, so the apply waits (at most `MODEL_WAIT_MS`: a project with no model must still get its template). */
  readonly modelReady: boolean;
}): void {
  const { request, projectId, conversationId } = params;
  const waited = useWaited(request !== undefined);
  const asked = request !== undefined && conversationId === undefined && projectId !== undefined;
  // Read fresh for this click: another administrator may have changed or removed the default since it was cached.
  const templates = useChatTemplates(projectId === undefined ? undefined : String(projectId), asked, true);
  const { mutateAsync: addParticipant } = useAddParticipantMutation();
  const { mutateAsync: pin } = usePinToNewConversation(projectId === undefined ? undefined : String(projectId));
  const { fetchOriginalDetails } = useFetchParticipantDetails();
  const latest = useStableRef(params);
  const done = useRef(false);

  // A request ends with the chat it was for: an open conversation or another project forgets it, and leaving the page
  // (or a second click, which remounts the chat) stops it opening a chat; the chat being made is still finished.
  const live = useRef({ cancelled: false });
  useEffect(() => {
    const token = { cancelled: false };
    live.current = token;
    return () => { token.cancelled = true; };
  }, [conversationId, projectId]);
  useEffect(() => {
    if (request !== undefined && conversationId !== undefined) request.consume();
  }, [request, conversationId]);

  const settled = (templates.isSuccess || templates.isError) && !templates.isFetching && (params.modelReady || waited);
  useEffect(() => {
    if (!asked || !settled || done.current) return;
    done.current = true;
    const token = live.current;
    const current = latest.current;
    current.request?.consume();
    const initial = templates.data?.find((template) => template.is_default);
    if (initial === undefined || initial.participants.length === 0 || current.projectId === undefined) return;
    const runtimeProject = current.projectId;
    void startFromTemplate(String(runtimeProject), initial, {
      apply: () => applyChatTemplate(initial.participants, {
        projectId: runtimeProject,
        fetchDetails: fetchOriginalDetails,
        addParticipant,
        createConversation: current.createConversation,
        pinSkill: async (conversationKey, skillId) => {
          await pin({ conversationId: conversationKey, request: { skill_id: skillId } });
        },
      }),
      read: (conversation) => conversationApi.details({ projectId: runtimeProject, id: conversation.id ?? '', messages_limit: 1 }),
    }).then((outcome) => {
      // Leaving the chat does not stop the start (the chat it makes is kept for the next click); it only stops it
      // opening the chat or speaking.
      if (token.cancelled) return;
      if (outcome.skipped.length > 0) current.request?.onSkipped(outcome.skipped);
      if (outcome.created !== undefined) current.onConversationCreated(outcome.created);
    });
  }, [asked, settled, templates.data, addParticipant, pin, fetchOriginalDetails, latest]);
}
