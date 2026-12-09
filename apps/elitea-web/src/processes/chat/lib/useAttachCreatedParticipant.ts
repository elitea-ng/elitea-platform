/**
 * The real attach path issue #867 wires up — split out of
 * `ChatWithEditors.hooks.ts` purely to keep that file under the §3.5
 * 400-line budget (same reason `editorParticipantAdapters.ts` is its own
 * file rather than inline there).
 *
 * POSTs a newly-created agent/pipeline/toolkit onto the CURRENT
 * conversation's participant list, via the same `useAddParticipantMutation`
 * (`@/entities/participant`) the "+" menu's existing-entity picker
 * (`widgets/chat-box`'s `useAddEntityParticipant`) already posts through.
 *
 * This is the FALLBACK for agents, pipelines and toolkits (issues 3361,
 * 3395): a created one normally goes to the chat box through the
 * created-participant channel (`@/shared/lib/createdParticipantChannel`),
 * which attaches it the way a picked one is attached — creating the
 * conversation first when the chat is still a draft — and makes an agent or
 * pipeline the active participant; this hook serves them only when no chat
 * box is listening. It returns `undefined` (skips the POST)
 * when there is no conversation to attach to.
 */
import { useCallback } from 'react';

import { useAddParticipantMutation, type Participant } from '@/entities/participant';

/** One participant-to-add entry, the wire shape `useAddParticipantMutation` posts — matches `entities/participant`'s own (unexported) `ParticipantAddInput`. */
export interface ParticipantAttachInput {
  readonly entity_name: string;
  readonly entity_meta?: Readonly<Record<string, unknown>>;
  readonly entity_settings?: Readonly<Record<string, unknown>>;
}

export type AttachCreatedParticipant = (input: ParticipantAttachInput) => Promise<readonly Participant[] | undefined>;

export function useAttachCreatedParticipant(projectId: string | undefined, conversationId: string | undefined): AttachCreatedParticipant {
  const { mutateAsync } = useAddParticipantMutation();
  return useCallback(
    async (participant: ParticipantAttachInput) => {
      if (projectId === undefined || conversationId === undefined) return undefined;
      try {
        return await mutateAsync({ projectId, conversationId, participants: [participant] });
      } catch (error) {
        // Same swallow-and-log the baseline's `useAgentCreation.js:76-79`
        // already established for this exact failure — creation itself
        // already succeeded and completed; only the attach step failed.
        console.error('Error adding participant:', error);
        return undefined;
      }
    },
    [mutateAsync, projectId, conversationId],
  );
}

/** `Participant`'s camelCase (`entityName`/`entityMeta.id`) back to the snake_case shape `useAgentCreation`'s `onAdded` callback declares. */
export function toAddedParticipantLike(participant: Participant): { readonly entity_name: string; readonly entity_meta?: { readonly id?: string } } {
  return {
    entity_name: participant.entityName,
    ...(participant.entityMeta?.id !== undefined ? { entity_meta: { id: participant.entityMeta.id } } : {}),
  };
}
