/**
 * The Ask panel's saved conversations, read back from the server (issue 3973).
 *
 * elitea-main writes BOTH turns of every Ask question into the ordinary tenant
 * chat tables — `source = 'inventory'`, a participant of
 * `entity_name = 'toolkit'`, filed hidden so it never surfaces in the main chat
 * list — when the invoke carries `X-Elitea-Inventory-Chat`. The browser writes
 * no turn: a client-authorable assistant turn would be forgery. What is left
 * here is to LIST, READ and DELETE, through the same conversation routes the
 * DeepWiki drawer uses (`widgets/deepwiki/api/wikiHistoryApi.ts`), with the
 * same disciplines: `unwrap*` because `eliteaFetch` resolves the transport
 * envelope, `hidden=only` because these are hidden, `mine=true` because one
 * member must not read another's questions.
 */
import { eliteaFetch } from '@/shared/api/generated/mutator';
import { unwrapBody, unwrapListPage } from '@/shared/api/unwrap';
import type { ChatSessionSummary } from '@/shared/ui/ChatSessionsMenu';

import type { AskTurn } from '../model/useInventoryAsk';

/** The conversation `source` the facade files an Ask conversation under. */
const ASK_SOURCE = 'inventory';
/** How many of a toolkit's conversations the panel lists. */
const CONVERSATION_PAGE_SIZE = 20;
/**
 * How many message groups one transcript is read with: the NEWEST ones, so a
 * long conversation resumes at its latest turns (the route applies the limit
 * in the order asked for, so `asc` would return the oldest).
 */
const TRANSCRIPT_LIMIT = 200;

/** One stored Ask conversation. */
export interface AskConversationSummary extends ChatSessionSummary {
  /** The key the conversation was opened under; resuming adopts it. */
  readonly chatKey: string | undefined;
}

interface ConversationRow {
  readonly id?: string | number;
  readonly name?: unknown;
  readonly updated_at?: unknown;
  readonly meta?: { readonly chat_key?: unknown } | undefined;
}

/** This toolkit's Ask conversations for the signed-in user, newest first. */
export async function listAskConversations(
  projectId: string,
  toolkitId: string,
): Promise<readonly AskConversationSummary[]> {
  const query = new URLSearchParams({
    source: ASK_SOURCE,
    entity_name: 'toolkit',
    entity_meta_id: toolkitId,
    hidden: 'only',
    mine: 'true',
    limit: String(CONVERSATION_PAGE_SIZE),
  });
  const response = await eliteaFetch(`/elitea_core/conversations/prompt_lib/${projectId}?${query.toString()}`);
  const { rows } = unwrapListPage<ConversationRow>(response, 'inventory ask conversations');
  return rows.map((row) => {
    const chatKey = typeof row.meta?.chat_key === 'string' ? row.meta.chat_key : undefined;
    return {
      id: String(row.id ?? ''),
      name: typeof row.name === 'string' ? row.name : '',
      updatedAt: typeof row.updated_at === 'string' ? row.updated_at : undefined,
      chatKey,
      resumable: chatKey !== undefined,
    };
  });
}

/** A message group as the conversation-details route embeds it. */
interface MessageGroupWire {
  readonly reply_to_id?: unknown;
  readonly meta?: { readonly result?: unknown; readonly is_error?: unknown } | undefined;
  readonly message_items?: readonly {
    readonly item_type?: unknown;
    readonly item_details?: { readonly content?: unknown } | undefined;
  }[];
}

function textOf(group: MessageGroupWire): string {
  for (const item of group.message_items ?? []) {
    if (item.item_type !== 'text_message') continue;
    const content = item.item_details?.content;
    if (typeof content === 'string') return content;
  }
  return '';
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/**
 * The entity ids a stored answer cited: `entities` (ids) and the `entity_id`
 * of each `citations` entry, de-duplicated in order — the two shapes an
 * `investigate` document carries them in.
 */
function citedEntities(result: unknown): readonly string[] {
  if (!isRecord(result)) return [];
  const ids: string[] = [];
  const add = (id: unknown) => {
    if (typeof id === 'string' && id !== '' && !ids.includes(id)) ids.push(id);
  };
  if (Array.isArray(result['entities'])) (result['entities'] as readonly unknown[]).forEach(add);
  if (Array.isArray(result['citations'])) {
    for (const citation of result['citations'] as readonly unknown[]) {
      if (isRecord(citation)) add(citation['entity_id']);
    }
  }
  return ids;
}

/**
 * Pair the stored groups into turns. The server writes the answer as the
 * REPLY to its question (`reply_to_id`), so a group with one is an answer and
 * joins the question before it. A question whose answer was never drained
 * (the tab closed while it ran) is kept with an empty answer, and an answer
 * whose question fell outside the page is dropped.
 */
function turnsFromGroups(groups: readonly MessageGroupWire[]): readonly AskTurn[] {
  const turns: AskTurn[] = [];
  for (const group of groups) {
    const isAnswer = group.reply_to_id !== undefined && group.reply_to_id !== null;
    const last = turns.at(-1);
    if (!isAnswer) {
      turns.push({ question: textOf(group), answer: '', entities: [] });
    } else if (last !== undefined && last.answer === '') {
      turns[turns.length - 1] = {
        ...last,
        answer: textOf(group),
        entities: citedEntities(group.meta?.result),
        // Set only when the server said so: absence is not a claim.
        ...(group.meta?.is_error === true ? { failed: true } : {}),
      };
    }
  }
  return turns;
}

/** One conversation's turns, oldest first. */
export async function loadAskTranscript(projectId: string, conversationId: string): Promise<readonly AskTurn[]> {
  const query = new URLSearchParams({ messages_limit: String(TRANSCRIPT_LIMIT), sort_order: 'desc' });
  const response = await eliteaFetch(
    `/elitea_core/conversation/prompt_lib/${projectId}/${conversationId}?${query.toString()}`,
  );
  const body = unwrapBody(response) as { message_groups?: readonly MessageGroupWire[] } | undefined;
  return turnsFromGroups([...(body?.message_groups ?? [])].reverse());
}

/** Delete one stored conversation, through the ordinary conversation delete. */
export async function deleteAskConversation(projectId: string, conversationId: string): Promise<void> {
  await eliteaFetch(`/elitea_core/conversation/prompt_lib/${projectId}/${conversationId}`, { method: 'DELETE' });
}
