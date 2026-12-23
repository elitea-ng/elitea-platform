/**
 * Which transcript is on screen, for the two guards that must tell "another
 * conversation" from "the same one" (issue 3556): the stream ownership guard
 * (#328, `useChatStreamTransport`) and the seed's conversation switch
 * (`useChatBoxData`).
 *
 * The loaded conversation's uuid alone cannot: it is `undefined` both for a
 * blank new chat (whose first send creates the row, and whose answer must keep
 * streaming while the route loads it) and for the next conversation while its
 * details load. In the second gap a fork's running turn was drawn into the
 * source chat after "Forked from". The route's id tells them apart:
 *
 * - a loaded conversation is its uuid;
 * - a route id still loading is the conversation this chat just created when it
 *   names that one, and `pending:<id>` otherwise (another conversation);
 * - no route id is a blank new chat (`undefined`).
 */
import { useState } from 'react';

type Created = { readonly id?: string | number; readonly uuid?: string };

function screenConversationKey(
  conversationUuid: string | undefined,
  pendingId: string | number | undefined,
  created: Created | undefined,
): string | undefined {
  if (conversationUuid !== undefined) return conversationUuid;
  if (pendingId === undefined) return undefined;
  const own = created?.uuid !== undefined && (String(created.id) === String(pendingId) || created.uuid === String(pendingId));
  return own ? created.uuid : `pending:${String(pendingId)}`;
}

export function useScreenConversationKey<C extends Created>(
  conversationUuid: string | undefined,
  pendingId: string | number | undefined,
  onCreated: (conversation: C) => void,
): { readonly key: string | undefined; readonly createdKey: string | undefined; readonly onCreated: (conversation: C) => void } {
  const [created, setCreated] = useState<Created>();
  return {
    key: screenConversationKey(conversationUuid, pendingId, created),
    createdKey: created?.uuid,
    onCreated: (conversation) => {
      setCreated(conversation);
      onCreated(conversation);
    },
  };
}
