import { useRouterState } from '@tanstack/react-router';

/**
 * The address of a chat: `/{project}/chat/{conversation}` (issue 4458).
 *
 * It names the project, so a copied address opens the right chat whatever
 * project the reader has selected, and it names the chat by its GUID, because
 * chat numbers restart in every project. The project is a number until
 * projects have a GUID of their own; the same address takes that GUID then.
 *
 * `/chat/{conversation}` and a chat number still open the chat; the page
 * replaces them with the full address once the chat is loaded
 * (`processes/chat/ui/ChatAddressGate.tsx`).
 */

/** Whole and positive, with no leading zero: `3f2a…` and `12abc` are not numbers. */
const WHOLE_NUMBER = /^[1-9]\d*$/;
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function isWholeNumberId(value: string): boolean {
  return WHOLE_NUMBER.test(value);
}

/** What an address may name a project or a chat by: a whole number or a whole GUID. */
export function isAddressId(value: string): boolean {
  return WHOLE_NUMBER.test(value) || GUID.test(value);
}

/** A chat as its callers hold it: a row with an optional GUID, or an id alone. */
export type AddressedChat = string | number | { readonly id?: string | number | undefined; readonly uuid?: string | null | undefined };

/** The GUID when the caller has one, else the id it has. */
export function chatAddressId(chat: AddressedChat): string {
  if (typeof chat !== 'object') return String(chat);
  return chat.uuid ? chat.uuid : String(chat.id ?? '');
}

/** The project a caller knows; none before one is selected, `null` for a folder that belongs to none. */
type ProjectRef = string | number | null | undefined;

function namesProject(projectId: ProjectRef): projectId is string | number {
  return projectId !== undefined && projectId !== null && isAddressId(String(projectId));
}

/** The router target of a chat, for `navigate` and `Link`. Without a project the chat opens in the selected one. */
export function chatRoute(projectId: ProjectRef, chat: AddressedChat) {
  const conversationId = chatAddressId(chat);
  if (!namesProject(projectId)) return { to: '/chat/$conversationId', params: { conversationId } } as const;
  return { to: '/$projectId/chat/$conversationId', params: { projectId: String(projectId), conversationId } } as const;
}

/** The same address as a path inside the app. */
export function chatPath(projectId: ProjectRef, chat: AddressedChat): string {
  const path = `/chat/${encodeURIComponent(chatAddressId(chat))}`;
  return namesProject(projectId) ? `/${encodeURIComponent(String(projectId))}${path}` : path;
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
