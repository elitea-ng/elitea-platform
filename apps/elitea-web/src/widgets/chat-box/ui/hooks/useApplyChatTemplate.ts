/**
 * "New chat" starts from the project's default chat template (issue 4237).
 *
 * Runs once for a "New chat" click that handed the chat box a request: reads the project's templates, and when one is
 * the default, adds its participants (`applyChatTemplate`) and opens the conversation with them. Landing on `/chat`
 * without that click, a chat made through the API, a schedule, the support assistant and a shared link carry no
 * request and are not touched. A project with no default, or a read that failed, leaves an ordinary new chat.
 */
import type { NewChatTemplateRequest } from '@/shared/lib/createdParticipantChannel';
import { useEffect, useRef } from 'react';

import { useChatTemplates } from '@/entities/chat-template';
import { usePinToNewConversation } from '@/entities/conversation-skill';
import { useAddParticipantMutation } from '@/entities/participant';
import { useFetchParticipantDetails } from '@/features/chat-participants';

import { applyChatTemplate } from './applyChatTemplate';
import type { CreatedConversation } from './useAddEntityParticipant.helpers';
import { useStableRef } from './useStableRef';

export function useApplyChatTemplate(params: {
  readonly request: NewChatTemplateRequest | undefined;
  readonly projectId: string | number | undefined;
  readonly conversationId: string | number | undefined;
  readonly createConversation: () => Promise<CreatedConversation | undefined>;
  readonly onConversationCreated: (conversation: CreatedConversation) => void;
}): void {
  const { request, projectId, conversationId } = params;
  const asked = request !== undefined && conversationId === undefined && projectId !== undefined;
  const templates = useChatTemplates(projectId === undefined ? undefined : String(projectId), asked);
  const { mutateAsync: addParticipant } = useAddParticipantMutation();
  const { mutateAsync: pin } = usePinToNewConversation(projectId === undefined ? undefined : String(projectId));
  const { fetchOriginalDetails } = useFetchParticipantDetails();
  const latest = useStableRef(params);
  const done = useRef(false);

  const settled = templates.isSuccess || templates.isError;
  useEffect(() => {
    if (!asked || !settled || done.current) return;
    done.current = true;
    const current = latest.current;
    current.request?.consume();
    const initial = templates.data?.find((template) => template.is_default);
    if (initial === undefined || initial.participants.length === 0 || current.projectId === undefined) return;
    const runtimeProject = current.projectId;
    void applyChatTemplate(initial.participants, {
      projectId: runtimeProject,
      fetchDetails: fetchOriginalDetails,
      addParticipant,
      createConversation: current.createConversation,
      pinSkill: async (conversationKey, skillId) => {
        await pin({ conversationId: conversationKey, request: { skill_id: skillId } });
      },
    }).then((outcome) => {
      if (outcome.skipped.length > 0) current.request?.onSkipped(outcome.skipped);
      if (outcome.created !== undefined) current.onConversationCreated(outcome.created);
    });
  }, [asked, settled, templates.data, addParticipant, pin, fetchOriginalDetails, latest]);
}
