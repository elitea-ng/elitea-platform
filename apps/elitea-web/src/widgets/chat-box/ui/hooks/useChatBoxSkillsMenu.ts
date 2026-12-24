/**
 * The "+" menu's Skills submenu (ADR-0050 amendment 3, decision 9): the
 * project's skills, each switched on when it is pinned to the conversation.
 * A switch pins or unpins the skill, so it shows in the conversation's Skills
 * section and applies to every later turn (A1.2). The `~` and `/skill` picks
 * in the message box stay the one-message pick.
 *
 * In a new chat the first pick creates the conversation and pins the skill to
 * it, as a pick of an agent or a toolkit in the same menu does (issue 4059).
 * Nothing is offered while a conversation loads or for a participant that
 * takes no skills. A refusal (five pins, a skill
 * that is gone) is said through `onError`, in the person's words.
 */
import { useCallback, useMemo, useState } from 'react';

import { useRouter } from '@tanstack/react-router';

import type { PlusChatButtonSkills } from '@/widgets/chat';
import { usePinToNewConversation } from '@/entities/conversation-skill';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';
import { wireId } from '@elitea/client-core/ids';

/** The part of the composer's skill state the submenu reads (`useChatSkillMention`'s result). */
export interface ChatBoxPinnableSkills {
  readonly pinnableSkills:
    | readonly { readonly skillId: string; readonly name: string; readonly pinned?: boolean | undefined; readonly argumentHint?: string | undefined }[]
    | undefined;
  readonly pinSkill: ((item: { readonly skillId: string }) => Promise<void>) | undefined;
  readonly unpinSkill: ((item: { readonly skillId: string }) => Promise<void>) | undefined;
}

/** Why a pin or unpin was refused; the server's own reason for the bound. */
function pinRefusalText(error: unknown): string {
  const status = error instanceof EliteaApiError && error.failure.kind === 'http' ? error.failure.status : undefined;
  if (status === 409) return t('chat.skills.limit', 'A conversation holds at most five skills. Remove one to add another.');
  if (status === 404) return t('chat.skills.unavailable', 'That skill is not available to you.');
  return t('chat.skills.failed', 'The skills could not be changed. Try again.');
}

type CreatedConversation = { readonly id?: string | number; readonly uuid?: string };

/** How a new chat gets its conversation: the send's own create, and the page's callback that opens it. */
export interface NewChatConversation {
  readonly create: (question: string) => Promise<CreatedConversation | undefined>;
  readonly onCreated: (conversation: CreatedConversation) => void;
}

/** Pins in a new chat. The page opens the conversation after the pin, so its first read has the skill; a refused pin still opens it. */
function useNewChatPin(projectId: string | undefined, newChat: NewChatConversation | undefined): ChatBoxPinnableSkills['pinSkill'] {
  const { mutateAsync } = usePinToNewConversation(projectId);
  return useMemo(() => {
    if (newChat === undefined || projectId === undefined) return undefined;
    return async ({ skillId }) => {
      const created = await newChat.create('');
      const conversationId = created?.uuid ?? created?.id;
      if (created === undefined || conversationId === undefined) throw new Error('The conversation was not created.');
      try {
        await mutateAsync({ conversationId: String(conversationId), request: { skill_id: wireId(skillId) } });
      } finally {
        newChat.onCreated(created);
      }
    };
  }, [mutateAsync, newChat, projectId]);
}

export function useChatBoxSkillsMenu(
  skill: ChatBoxPinnableSkills,
  onError: (message: string) => void,
  chat: { readonly projectId: string | undefined; readonly newChat: NewChatConversation | undefined },
): PlusChatButtonSkills | undefined {
  const { pinnableSkills, unpinSkill } = skill;
  const pinInNewChat = useNewChatPin(chat.projectId, chat.newChat);
  const pinSkill = skill.pinSkill ?? pinInNewChat;
  const [pending, setPending] = useState<string | null>(null);
  // Optional chaining: a widget test may mount the composer outside a RouterProvider.
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | undefined;
  const onCreate = useCallback(() => {
    void router?.navigate({ to: '/skills/create' });
  }, [router]);
  const onToggle = useCallback(
    (item: { readonly id: string; readonly pinned: boolean }) => {
      const change = item.pinned ? unpinSkill : pinSkill;
      if (change === undefined) return;
      setPending(item.id);
      change({ skillId: item.id })
        .catch((error: unknown) => onError(pinRefusalText(error)))
        .finally(() => setPending(null));
    },
    [pinSkill, unpinSkill, onError],
  );
  return useMemo(() => {
    if (pinnableSkills === undefined || pinSkill === undefined) return undefined;
    return {
      items: pinnableSkills.map((entry) => ({
        id: entry.skillId,
        name: entry.name,
        pinned: entry.pinned === true,
        ...(entry.argumentHint !== undefined ? { argumentHint: entry.argumentHint } : {}),
        ...(pending === entry.skillId ? { pending: true } : {}),
      })),
      onToggle,
      onCreate,
    };
  }, [pinnableSkills, pinSkill, pending, onToggle, onCreate]);
}
