import { useRouterState } from '@tanstack/react-router';

/**
 * The address of a chat: `/{project}/chat/{conversation}` (issue 4458).
 *
 * It names the project, so a copied address opens the right chat whatever
 * project the reader has selected, and it names both by their GUID.
 *
 * `/chat/{conversation}` still opens the chat; the page replaces it with the
 * full address once the chat is loaded (`processes/chat/ui/ChatAddressGate.tsx`).
 * An address with an old number in it is not an address: it shows the page
 * that says nothing was found.
 */

const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** What an address may name a project or a chat by: a whole GUID. */
export function isAddressId(value: string): boolean {
  return GUID.test(value);
}

/** A chat as its callers hold it: a row with an optional GUID, or an id alone. */
export type AddressedChat = string | { readonly id?: string | undefined; readonly uuid?: string | null | undefined };

/** The chat's GUID: its id, else the `uuid` an older answer carries. */
export function chatAddressId(chat: AddressedChat): string {
  if (typeof chat !== 'object') return chat;
  return chat.id || chat.uuid || '';
}

/** The project a caller knows; none before one is selected, `null` for a folder that belongs to none. */
type ProjectRef = string | null | undefined;

function namesProject(projectId: ProjectRef): projectId is string {
  return projectId !== undefined && projectId !== null && isAddressId(projectId);
}

/** The router target of a chat, for `navigate` and `Link`. Without a project the chat opens in the selected one. */
export function chatRoute(projectId: ProjectRef, chat: AddressedChat) {
  const conversationId = chatAddressId(chat);
  if (!namesProject(projectId)) return { to: '/chat/$conversationId', params: { conversationId } } as const;
  return { to: '/$projectId/chat/$conversationId', params: { projectId, conversationId } } as const;
}

/** The same address as a path inside the app. */
export function chatPath(projectId: ProjectRef, chat: AddressedChat): string {
  const path = `/chat/${encodeURIComponent(chatAddressId(chat))}`;
  return namesProject(projectId) ? `/${encodeURIComponent(projectId)}${path}` : path;
}

/** `/3/chat/x` read as `/chat/x`; every other pathname as it is. */
export function withoutChatProject(pathname: string): string {
  const match = /^\/([^/]+)(\/chat\/[^/]+\/?)$/.exec(pathname);
  return match?.[1] !== undefined && match[2] !== undefined && isAddressId(match[1]) ? match[2] : pathname;
}

/** The router's pathname for code that asks which section is on screen: a chat is under `/chat` whatever project its address names. */
export function useSectionPathname(): string {
  return useRouterState({ select: (state) => withoutChatProject(state.location.pathname) });
}
