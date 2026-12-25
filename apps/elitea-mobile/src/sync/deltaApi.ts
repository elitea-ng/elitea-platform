import { z } from 'zod';

import type { ApiClient } from '@/api/client';
import { unwrap } from '@/api/errors';
import type { ConversationMessage, ConversationSummary, ListKind, Notification } from '@/db/repo';
import { LOCAL_WORK_SOURCE } from '@/features/localWork/model';
import { log } from '@/lib/log';
import { objectIdSchema, parseObjectId, type ObjectId } from '@/api/ids';

/**
 * The three `changes_since` reads (ADR-0025 WP6; overlay at server 7665eb30f).
 * Every delta page is validated here, at the boundary: a malformed page
 * throws `DeltaShapeError` (the sync keeps its cursor and tries again later),
 * a malformed row is skipped (one bad row must not stall the list forever).
 */

/** Rows and tombstones each; the server's default and maximum. */
export const DELTA_LIMIT = 100;

/**
 * One removal, named by the GUID of what was removed (the contract's `id`, ADR-0068). A tombstone that names nothing the app can
 * use is skipped and counted, like a malformed row.
 */
export interface Tombstone {
  id: ObjectId;
  /** `deleted` | `access_lost`; any other reason is a removal too. */
  reason: string;
  deleted_at: string;
}

const TombstoneBase = z.object({
  id: z.unknown(),
  uuid: z.string().max(64).nullish(),
  reason: z.string().max(64),
  deleted_at: z.string().max(64),
});

const readTombstone = (raw: unknown): Tombstone | null => {
  const parsed = TombstoneBase.safeParse(raw);
  if (!parsed.success) return null;
  const id = parseObjectId(parsed.data.id);
  return id === null ? null : { id, reason: parsed.data.reason, deleted_at: parsed.data.deleted_at };
};

const Envelope = z.looseObject({
  tombstones: z.array(z.unknown()).nullish(),
  next_cursor: z.string().min(1).max(1024),
  has_more: z.boolean(),
});

const ConversationRow = z.looseObject({ id: objectIdSchema });
const MessageRow = z.looseObject({ id: objectIdSchema });
const NotificationRow = z.looseObject({ id: objectIdSchema, is_seen: z.boolean().optional() });

export interface DeltaPage<Row> {
  rows: Row[];
  tombstones: Tombstone[];
  nextCursor: string;
  hasMore: boolean;
}

export class DeltaShapeError extends Error {
  constructor(readonly list: string) {
    super(`changes_since page of ${list} has an unexpected shape`);
    this.name = 'DeltaShapeError';
  }
}

function parsePage<Row>(
  list: string,
  body: unknown,
  rowsKey: 'rows' | 'items',
  rowSchema: z.ZodType,
): DeltaPage<Row> {
  const envelope = Envelope.safeParse(body);
  // A Go nil slice is marshalled as null: an empty page.
  const rawRows = (body as Record<string, unknown> | null)?.[rowsKey] ?? [];
  // No next_cursor: a server without incremental sync answered the legacy page.
  if (!envelope.success || !Array.isArray(rawRows)) throw new DeltaShapeError(list);
  let skipped = 0;
  const rows: Row[] = [];
  for (const raw of rawRows) {
    if (rowSchema.safeParse(raw).success) rows.push(raw as Row);
    else skipped++;
  }
  const tombstones: Tombstone[] = [];
  for (const raw of envelope.data.tombstones ?? []) {
    const parsed = readTombstone(raw);
    if (parsed !== null) tombstones.push(parsed);
    else skipped++;
  }
  if (skipped > 0) log.warn('skipped malformed delta entries', { list, skipped });
  return { rows, tombstones, nextCursor: envelope.data.next_cursor, hasMore: envelope.data.has_more };
}

/**
 * The `archived` mode of the conversation delta (client contract 1.10, which requires a 1.10
 * client to send it on every delta call). `include`: archived rows stay rows, with
 * `is_archived: true` (the full sync too), so a chat archived elsewhere keeps its offline
 * transcript and the store leaves it out of the list, Pinned and search; an unarchive
 * re-delivers it with `is_archived: false`. Without it (a server before 1.10) an archive is
 * an `access_lost` tombstone.
 */
export type ConversationDeltaArchived = 'include';

export async function fetchConversationChanges(
  client: ApiClient,
  projectId: ObjectId,
  cursor: string,
  signal?: AbortSignal,
  kind: ListKind = 'chat',
  options: { archived?: ConversationDeltaArchived } = {},
): Promise<DeltaPage<ConversationSummary>> {
  const body = await unwrap(
    client.GET('/elitea_core/conversations/prompt_lib/{project_id}', {
      params: {
        path: { project_id: projectId },
        // The cursor is bound to the filter: always the same list, `mine=true` (and, for the
        // Local work list, `source=local_work`, which the Chats list never carries), and the
        // `archived` mode (a cursor of another mode is refused, and the list resyncs).
        query: {
          mine: true,
          limit: DELTA_LIMIT,
          changes_since: cursor,
          ...(kind === 'local_work' ? { source: LOCAL_WORK_SOURCE } : {}),
          ...(options.archived !== undefined ? { archived: options.archived } : {}),
        },
      },
      signal,
    }),
  );
  return parsePage<ConversationSummary>('conversations', body, 'rows', ConversationRow);
}

export async function fetchMessageChanges(
  client: ApiClient,
  projectId: ObjectId,
  conversationId: ObjectId,
  cursor: string,
  signal?: AbortSignal,
): Promise<DeltaPage<ConversationMessage>> {
  const body = await unwrap(
    client.GET('/elitea_core/messages/prompt_lib/{project_id}/{conversation_id}', {
      params: {
        // The transcript list takes the numeric id; its cursor is bound to it.
        path: { project_id: projectId, conversation_id: conversationId },
        query: { limit: DELTA_LIMIT, changes_since: cursor },
      },
      signal,
    }),
  );
  return parsePage('messages', body, 'items', MessageRow);
}

export async function fetchNotificationChanges(
  client: ApiClient,
  projectId: ObjectId,
  cursor: string,
  signal?: AbortSignal,
): Promise<DeltaPage<Notification>> {
  const body = await unwrap(
    client.GET('/notifications/notifications/prompt_lib/{project_id}', {
      params: {
        path: { project_id: projectId },
        // Any paging, filter or sort parameter next to changes_since is a 400.
        query: { limit: DELTA_LIMIT, changes_since: cursor },
      },
      signal,
    }),
  );
  return parsePage('notifications', body, 'rows', NotificationRow);
}
