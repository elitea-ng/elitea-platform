/**
 * Which transcript is on screen, for the two guards that must tell "another
 * conversation" from "the same one" (issue 3556): the stream ownership guard
 * (#328, `useChatStreamTransport`) and the seed's conversation switch
 * (`useChatBoxData`).
 *
 * The loaded conversation's id alone cannot: it is `undefined` both for a
 * blank new chat (whose first send creates the row, and whose answer must keep
 * streaming while the route loads it) and for the next conversation while its
 * details load. In the second gap a fork's running turn was drawn into the
 * source chat after "Forked from". The route's id tells them apart:
 *
 * - a loaded conversation is its id;
 * - a route id still loading is the conversation this chat just created when it
 *   names that one, and `pending:<id>` otherwise (another conversation);
 * - no route id is a blank new chat (`undefined`).
 */
import { useState } from 'react';

type Created = { readonly id?: string };

function screenConversationKey(
  conversationUuid: string | undefined,
  pendingId: string | undefined,
  created: Created | undefined,
): string | undefined {
  if (conversationUuid !== undefined) return conversationUuid;
  if (pendingId === undefined) return undefined;
  const own = created?.id !== undefined && created.id === pendingId;
  return own ? created.id : `pending:${pendingId}`;
}

export function useScreenConversationKey<C extends Created>(
  conversationUuid: string | undefined,
  pendingId: string | undefined,
  onCreated: (conversation: C) => void,
): { readonly key: string | undefined; readonly createdKey: string | undefined; readonly onCreated: (conversation: C) => void } {
  const [created, setCreated] = useState<Created>();
  return {
    key: screenConversationKey(conversationUuid, pendingId, created),
    createdKey: created?.id,
    onCreated: (conversation) => {
      setCreated(conversation);
      onCreated(conversation);
    },
  };
}
