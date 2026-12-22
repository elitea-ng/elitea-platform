/**
 * Reads and changes the skills pinned to a conversation (`listConversationSkills`,
 * `pinConversationSkill`, `unpinConversationSkill`).
 *
 * The server holds the list and the bound; a client only asks. A pin names a
 * project skill by id or a Marketplace listing version by reference, and never
 * carries text: the text is read when each turn starts, under the caller's own
 * visibility (ADR-0050 amendment 1, A1.2).
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  listConversationSkills,
  pinConversationSkill,
  unpinConversationSkill,
  updateConversationSkillSettings,
} from '@/shared/api/generated/chat/chat';
import type { ConversationSkillPin, PinConversationSkillRequest } from '@/shared/api/generated/model';
import { unwrapListPage } from '@/shared/api/unwrap';

/** How many skills one conversation may hold: the five a turn may invoke, shared with the message's own picks. */
export const CONVERSATION_SKILL_LIMIT = 5;

export const conversationSkillKeys = {
  all: (projectId: string) => ['conversation-skills', projectId] as const,
  list: (projectId: string, conversationId: string) => ['conversation-skills', projectId, conversationId] as const,
};

/** The conversation's skills: its pins, oldest first, and whether the model may use the project's skills. */
export interface ConversationSkillsRead {
  readonly pins: readonly ConversationSkillPin[];
  /** "Let the model use project skills" (client contract 1.121, ADR-0050 amendment 3); on when the server does not say. */
  readonly modelSkills: boolean;
}

async function readConversationSkills(projectId: string, conversationId: string): Promise<ConversationSkillsRead> {
  const response = await listConversationSkills(projectId, conversationId);
  const body = (response as { readonly data?: { readonly model_skills?: unknown } }).data;
  return {
    pins: unwrapListPage<ConversationSkillPin>(response, 'conversationSkills').rows,
    modelSkills: body?.model_skills !== false,
  };
}

function useConversationSkillsRead<T>(projectId: string | undefined, conversationId: string | undefined, select: (read: ConversationSkillsRead) => T) {
  return useQuery({
    queryKey: conversationSkillKeys.list(projectId ?? '', conversationId ?? ''),
    queryFn: () => readConversationSkills(projectId ?? '', conversationId ?? ''),
    select,
    enabled: projectId !== undefined && projectId !== '' && conversationId !== undefined && conversationId !== '',
  });
}

const selectPins = (read: ConversationSkillsRead): readonly ConversationSkillPin[] => read.pins;
const selectModelSkills = (read: ConversationSkillsRead): boolean => read.modelSkills;

/** The pins of a conversation, oldest first. Nothing is read without a project and a saved conversation. */
export function useConversationSkills(projectId: string | undefined, conversationId: string | undefined) {
  return useConversationSkillsRead(projectId, conversationId, selectPins);
}

/** The conversation's "Let the model use project skills", from the same read as its pins. */
export function useConversationModelSkills(projectId: string | undefined, conversationId: string | undefined) {
  return useConversationSkillsRead(projectId, conversationId, selectModelSkills);
}

/** Sets "Let the model use project skills"; the server audits the change. Rejects with its refusal. */
export function useSetConversationModelSkills(projectId: string | undefined, conversationId: string | undefined) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (on: boolean) => updateConversationSkillSettings(projectId ?? '', conversationId ?? '', { model_skills: on }),
    onSuccess: async () => {
      if (projectId !== undefined && conversationId !== undefined) {
        await queryClient.invalidateQueries({ queryKey: conversationSkillKeys.list(projectId, conversationId) });
      }
    },
  });
}

/** Pins to a conversation that was just created, before the page has its id (a new chat's first pick, issue 4059). Rejects with the refusal. */
export function usePinToNewConversation(projectId: string | undefined) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ conversationId, request }: { readonly conversationId: string; readonly request: PinConversationSkillRequest }) =>
      pinConversationSkill(projectId ?? '', conversationId, request),
    onSuccess: (_pin, { conversationId }) => queryClient.invalidateQueries({ queryKey: conversationSkillKeys.list(projectId ?? '', conversationId) }),
  });
}

/** Pin and unpin; each refreshes the list. A refusal (404, 409 at five) rejects, so the caller can say why. */
export function useConversationSkillMutations(projectId: string | undefined, conversationId: string | undefined) {
  const queryClient = useQueryClient();
  const refresh = async (): Promise<void> => {
    if (projectId !== undefined && conversationId !== undefined) {
      await queryClient.invalidateQueries({ queryKey: conversationSkillKeys.list(projectId, conversationId) });
    }
  };
  return {
    pin: useMutation({
      mutationFn: (request: PinConversationSkillRequest) =>
        pinConversationSkill(projectId ?? '', conversationId ?? '', request),
      onSuccess: refresh,
    }),
    unpin: useMutation({
      mutationFn: (pinId: number) => unpinConversationSkill(projectId ?? '', conversationId ?? '', pinId),
      onSuccess: refresh,
    }),
  };
}
