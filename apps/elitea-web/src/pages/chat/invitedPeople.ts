/**
 * The people invited to a new chat, as rows of the Participants list (issue
 * 4094). They join with the first message, so until then no participant row
 * exists on the server. The rows are read-only: "Invite Users" in the "+"
 * menu is where the person changes them.
 */
import { personName } from '@/shared/lib/personName';
import type { ChatBoxProps } from '@/widgets/chat-box';

type ActiveConversation = NonNullable<ChatBoxProps['conversation']>['active'];
export type InvitedPeople = readonly Readonly<Record<string, unknown>>[];

export const NOBODY_INVITED: InvitedPeople = [];

export function withInvitedPeople(conversation: ActiveConversation | undefined, invited: InvitedPeople = NOBODY_INVITED): ActiveConversation | undefined {
  if (conversation?.isNew !== true || invited.length === 0) return conversation;
  const rows = invited.map((person) => ({
    id: `invited:${String(person['id'])}`,
    entity_name: 'user',
    entity_meta: { id: person['id'], name: personName(person) },
    meta: { user_name: personName(person), user_avatar: person['avatar'] },
  }));
  return { ...conversation, participants: [...(conversation.participants ?? []), ...rows] };
}
