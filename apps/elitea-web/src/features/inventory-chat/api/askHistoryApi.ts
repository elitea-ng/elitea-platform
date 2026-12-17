/**
 * The Ask panel's saved conversations, read back from the server (issue 3973).
 *
 * elitea-main writes BOTH turns of every Ask question into the ordinary tenant
 * chat tables — `source = 'inventory'`, a participant of
 * `entity_name = 'toolkit'`, filed hidden so it never surfaces in the main chat
 * list — when the invoke carries `X-Elitea-Inventory-Chat`. Listing, reading
 * and deleting are shared with the DeepWiki chat
 * (`shared/api/toolkitConversations.ts`, issue 3990); what is Inventory's is
 * the chat key's field (`meta.chat_key`) and how stored groups pair into
 * turns with their citations.
 */
import {
  deleteToolkitConversation,
  listToolkitConversations,
  loadStoredGroups,
  type StoredGroup,
  type ToolkitConversation,
} from '@/shared/api/toolkitConversations';
import type { ChatSessionSummary } from '@/shared/ui/ChatSessionsMenu';

import { type AskCitation, type AskTurn, citedSources, entityIdsField } from '../model/askDocument';

/** One stored Ask conversation. */
export interface AskConversationSummary extends ToolkitConversation, ChatSessionSummary {}

/** This toolkit's Ask conversations for the signed-in user, newest first. */
export async function listAskConversations(
  projectId: string,
  toolkitId: string,
): Promise<readonly AskConversationSummary[]> {
  const rows = await listToolkitConversations({ projectId, toolkitId, source: 'inventory', keyField: 'chat_key' });
  return rows.map((row) => ({ ...row, resumable: row.chatKey !== undefined }));
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/**
 * What a stored answer cited. The facade keeps the engine's `citations` array
 * in `meta.result`, so a resumed turn goes through the same parser as a live
 * one (`citedSources`) and shows the same chips.
 */
function storedCitations(result: unknown): readonly AskCitation[] {
  return citedSources(isRecord(result) ? result : undefined);
}

/**
 * Pair the stored groups into turns. The server writes the answer as the
 * REPLY to its question, so a group with one is an answer and joins the
 * question before it. A question whose answer was never drained (the tab
 * closed while it ran) is kept with an empty answer, and an answer whose
 * question fell outside the page is dropped.
 */
function turnsFromGroups(groups: readonly StoredGroup[]): readonly AskTurn[] {
  const turns: AskTurn[] = [];
  for (const group of groups) {
    const last = turns.at(-1);
    if (!group.isAnswer) {
      turns.push({ question: group.text, answer: '', citations: [] });
    } else if (last !== undefined && last.answer === '') {
      const result = group.meta['result'];
      turns[turns.length - 1] = {
        ...last,
        answer: group.text,
        citations: storedCitations(result),
        // The stored `entities` too, so a resumed answer can be shown in the graph (#3972).
        ...entityIdsField(isRecord(result) ? result : undefined),
        // Set only when the server said so: absence is not a claim.
        ...(group.meta['is_error'] === true ? { failed: true } : {}),
      };
    }
  }
  return turns;
}

/** One conversation's turns, oldest first. */
export async function loadAskTranscript(projectId: string, conversationId: string): Promise<readonly AskTurn[]> {
  return turnsFromGroups(await loadStoredGroups(projectId, conversationId));
}

/** Delete one stored conversation, through the ordinary conversation delete. */
export function deleteAskConversation(projectId: string, conversationId: string): Promise<void> {
  return deleteToolkitConversation(projectId, conversationId);
}
