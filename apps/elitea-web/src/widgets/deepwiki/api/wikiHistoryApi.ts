/**
 * Reading a wiki chat back from the server.
 *
 * elitea-main writes both turns of every wiki chat into the ordinary tenant
 * chat tables — `source = 'deepwiki'`, a participant of `entity_name =
 * 'toolkit'` — so what is left for the browser is to READ them, list them and
 * delete one. Those three calls are shared with the Inventory Ask panel
 * (`shared/api/toolkitConversations.ts`, issue 3990); what is DeepWiki's is
 * the chat key's field (`meta.wiki_chat_key`) and how a stored group becomes
 * one of the drawer's messages.
 */
import {
  deleteToolkitConversation,
  findToolkitConversation,
  listToolkitConversations,
  loadStoredGroups,
  type StoredGroup,
  type ToolkitConversation,
} from '@/shared/api/toolkitConversations';
import type { ChatCapability, ChatMessage } from '@/features/wiki-chat';
import type { ProjectId, ToolkitId } from '@elitea/client-core/ids';

/** One of a toolkit's stored wiki conversations. */
export type WikiConversationSummary = ToolkitConversation;

/**
 * This toolkit's wiki conversations for the signed-in user, newest first.
 * `entity_meta_id` scopes the list to ONE wiki: the conversation's participant
 * is the toolkit row, written by the server when the conversation was opened.
 */
export function listWikiConversations(
  projectId: ProjectId | string,
  toolkitId: ToolkitId | string,
): Promise<readonly WikiConversationSummary[]> {
  return listToolkitConversations({ projectId, toolkitId, source: 'deepwiki', keyField: 'wiki_chat_key' });
}

/** One of this toolkit's wiki conversations by id, past the listing's first page. */
export function findWikiConversation(
  projectId: ProjectId | string,
  toolkitId: ToolkitId | string,
  conversationId: string,
): Promise<WikiConversationSummary | undefined> {
  return findToolkitConversation({ projectId, toolkitId, source: 'deepwiki', keyField: 'wiki_chat_key' }, conversationId);
}

/**
 * One conversation's turns, in the drawer's own message shape: its newest
 * groups, oldest first.
 *
 * The mapping is deliberately narrow. A stored wiki turn is one text item and
 * nothing else, so a group with no text is DROPPED rather than rendered as an
 * empty bubble. `reply_to_id` says which side spoke.
 */
export async function loadWikiTranscript(
  projectId: ProjectId | string,
  conversationId: string,
): Promise<readonly ChatMessage[]> {
  return messagesFromGroups(await loadStoredGroups(projectId, conversationId));
}

function messagesFromGroups(groups: readonly StoredGroup[]): readonly ChatMessage[] {
  const messages: ChatMessage[] = [];
  for (const group of groups) {
    if (group.text === '') continue;
    if (group.isAnswer) {
      messages.push({
        role: 'assistant',
        content: group.text,
        // `isError` is set only when the server said so. Absence is not a
        // claim, and reading it as one would paint every restored answer red.
        ...(group.meta['is_error'] === true ? { isError: true } : {}),
      });
      continue;
    }
    const capability = capabilityOf(group.meta['capability']);
    messages.push({ role: 'user', content: group.text, ...(capability ? { capability } : {}) });
  }
  return messages;
}

function capabilityOf(capability: unknown): ChatCapability | undefined {
  return capability === 'ask' || capability === 'research' ? capability : undefined;
}

/** Delete one stored wiki conversation, through the ordinary conversation delete. */
export function deleteWikiConversation(projectId: ProjectId | string, conversationId: string): Promise<void> {
  return deleteToolkitConversation(projectId, conversationId);
}
