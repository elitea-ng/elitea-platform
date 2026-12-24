/**
 * A provider toolkit's saved chats, read back from the server: the DeepWiki
 * wiki chat (`source = 'deepwiki'`) and the Inventory Ask panel
 * (`source = 'inventory'`) both file every question and its answer as an
 * ordinary tenant conversation, hidden from the chat list, with the toolkit
 * as its participant (issues 873, 3973, 3990).
 *
 * ONE READER FOR BOTH, lifted out of `widgets/deepwiki/api/wikiHistoryApi.ts`
 * and `features/inventory-chat/api/askHistoryApi.ts`, which carried the same
 * three calls with different constants. What stays in each slice is how a
 * stored group becomes ITS turn shape; listing, reading and deleting are here.
 *
 * NO NEW ENDPOINT. These are the conversation routes the chat page already
 * calls. The listing asks two more questions of them: `hidden=only`, because
 * these conversations are filed hidden, and `mine=true`, because the listing
 * does not read `is_private` and one member must not read another's
 * questions. The browser writes no turn: a client-authorable assistant turn
 * would be forgery. Delete is the ordinary conversation delete.
 *
 * `unwrap*` because `eliteaFetch` resolves the transport ENVELOPE: reading a
 * field off it yields `undefined` on a 200 (issue #132).
 */
import { eliteaFetch } from './generated/mutator';
import { unwrapBody, unwrapListPage } from './unwrap';
import type { ProjectId, ToolkitId } from '@elitea/client-core/ids';

/** How many of a toolkit's conversations one listing returns. */
const CONVERSATION_PAGE_SIZE = 20;

/**
 * How many message groups one transcript is read with: the NEWEST ones, so a
 * long conversation resumes at its latest turns (the route applies the limit
 * in the order asked for, so `asc` would return the oldest).
 */
const TRANSCRIPT_LIMIT = 200;

/** One of a toolkit's stored conversations. */
export interface ToolkitConversation {
  readonly id: string;
  readonly name: string;
  readonly updatedAt: string | undefined;
  /** The browser-side key the conversation was opened under; resuming adopts it. */
  readonly chatKey: string | undefined;
}

interface ConversationRow {
  readonly id?: string | number;
  readonly name?: unknown;
  readonly updated_at?: unknown;
  readonly meta?: Readonly<Record<string, unknown>> | undefined;
}

/** Which toolkit's conversations, and where its rows keep their chat key. */
export interface ToolkitConversationScope {
  readonly projectId: ProjectId | string;
  readonly toolkitId: ToolkitId | string;
  /** The conversation `source` the facade files them under. */
  readonly source: 'deepwiki' | 'inventory';
  /** The `meta` field holding the chat key (`wiki_chat_key`, `chat_key`). */
  readonly keyField: string;
}

/** This toolkit's conversations for the signed-in user, newest first. */
export async function listToolkitConversations(
  scope: ToolkitConversationScope,
): Promise<readonly ToolkitConversation[]> {
  const query = new URLSearchParams({
    source: scope.source,
    entity_name: 'toolkit',
    entity_meta_id: String(scope.toolkitId),
    hidden: 'only',
    mine: 'true',
    limit: String(CONVERSATION_PAGE_SIZE),
  });
  const response = await eliteaFetch(
    `/elitea_core/conversations/prompt_lib/${String(scope.projectId)}?${query.toString()}`,
  );
  const { rows } = unwrapListPage<ConversationRow>(response, `${scope.source} toolkit conversations`);
  return rows.map((row) => {
    const key = row.meta?.[scope.keyField];
    return {
      id: String(row.id ?? ''),
      name: typeof row.name === 'string' ? row.name : '',
      updatedAt: typeof row.updated_at === 'string' ? row.updated_at : undefined,
      chatKey: typeof key === 'string' ? key : undefined,
    };
  });
}

interface ConversationDetailWire extends ConversationRow {
  readonly source?: unknown;
  readonly participants?: readonly {
    readonly entity_name?: unknown;
    readonly entity_meta?: { readonly id?: unknown } | undefined;
  }[];
}

/** The detail's chat key when it is this scope's: its source, its toolkit participant. */
function chatKeyOf(body: ConversationDetailWire, scope: ToolkitConversationScope): string | undefined {
  const ours = (body.participants ?? []).some(
    (participant) =>
      participant.entity_name === 'toolkit' && String(participant.entity_meta?.id) === String(scope.toolkitId),
  );
  const key = body.meta?.[scope.keyField];
  return body.source === scope.source && ours && typeof key === 'string' ? key : undefined;
}

/**
 * One of this toolkit's conversations by id, for a link to one the listing's
 * first page no longer reaches (it holds the newest 20). The server decides
 * whether the caller may read it; a refusal, or a conversation of another
 * source or toolkit, is `undefined`.
 */
export async function findToolkitConversation(
  scope: ToolkitConversationScope,
  conversationId: string,
): Promise<ToolkitConversation | undefined> {
  let body: ConversationDetailWire | undefined;
  try {
    const response = await eliteaFetch(
      `/elitea_core/conversation/prompt_lib/${String(scope.projectId)}/${conversationId}?messages_limit=0`,
    );
    body = unwrapBody(response) as ConversationDetailWire | undefined;
  } catch {
    return undefined;
  }
  const key = body === undefined ? undefined : chatKeyOf(body, scope);
  if (body === undefined || key === undefined) return undefined;
  return {
    id: String(body.id ?? conversationId),
    name: typeof body.name === 'string' ? body.name : '',
    updatedAt: typeof body.updated_at === 'string' ? body.updated_at : undefined,
    chatKey: key,
  };
}

/** One stored message group, reduced to what a toolkit chat renders. */
export interface StoredGroup {
  /** The server files an answer as the REPLY to its question. */
  readonly isAnswer: boolean;
  /** The group's text item; '' when it has none. */
  readonly text: string;
  readonly meta: Readonly<Record<string, unknown>>;
}

interface MessageGroupWire {
  readonly reply_to_id?: unknown;
  readonly meta?: Readonly<Record<string, unknown>> | undefined;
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

/** One conversation's newest groups, oldest first. */
export async function loadStoredGroups(
  projectId: ProjectId | string,
  conversationId: string,
): Promise<readonly StoredGroup[]> {
  const query = new URLSearchParams({ messages_limit: String(TRANSCRIPT_LIMIT), sort_order: 'desc' });
  const response = await eliteaFetch(
    `/elitea_core/conversation/prompt_lib/${String(projectId)}/${conversationId}?${query.toString()}`,
  );
  const body = unwrapBody(response) as { message_groups?: readonly MessageGroupWire[] } | undefined;
  return [...(body?.message_groups ?? [])].reverse().map((group) => ({
    isAnswer: group.reply_to_id !== undefined && group.reply_to_id !== null,
    text: textOf(group),
    meta: group.meta ?? {},
  }));
}

/**
 * Delete one stored conversation, through the ordinary conversation delete.
 * The route answers 204 with no body, so there is nothing to unwrap.
 */
export async function deleteToolkitConversation(projectId: ProjectId | string, conversationId: string): Promise<void> {
  await eliteaFetch(`/elitea_core/conversation/prompt_lib/${String(projectId)}/${conversationId}`, {
    method: 'DELETE',
  });
}
