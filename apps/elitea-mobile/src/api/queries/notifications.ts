import { useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { z } from 'zod';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { unwrap } from '@/api/errors';
import type { components } from '@/api/generated/elitea.gen';
import { queryKeys } from '@/api/queries/keys';
import { offlineStore } from '@/db/offlineStore';
import type { Db } from '@/db/sql';
import { log } from '@/lib/log';
import { offlineNotifications, offlineUnseenCount, readWithFallback } from '@/sync/offlineReads';
import { isObjectId, objectIdSchema, type ObjectId, projectOrPlatformIdSchema, requireId } from '@/api/ids';

export type Notification = components['schemas']['Notification'];

/** Enough that equal notifications fold into one row (`groupNotifications`) instead of filling the inbox. */
export const NOTIFICATIONS_PAGE_SIZE = 100;
/** The most rows one list request may ask for (the server's cap). */
const CLEAR_PAGE_SIZE = 1000;
const CLEAR_MAX_PAGES = 20;

/** Falls back to the offline store when the workspace does not answer (soon, DEF-R5). */
function withOfflineFallback<T>(
  online: (signal: AbortSignal | undefined) => Promise<T>,
  offline: () => Promise<T | null>,
  signal: AbortSignal | undefined,
): Promise<T> {
  return readWithFallback(online, offline, { signal });
}

export async function fetchUnseenCount(projectId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal) {
  return withOfflineFallback(
    async (deadline) => {
      const page = await unwrap(
        client.GET('/notifications/notifications/prompt_lib/{project_id}', {
          params: { path: { project_id: projectId }, query: { only_new: true, only_total: true } },
          signal: deadline,
        }),
      );
      return typeof page?.total === 'number' && page.total >= 0 ? page.total : 0;
    },
    () => offlineUnseenCount(projectId),
    signal,
  );
}

export async function fetchNotifications(projectId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal) {
  return withOfflineFallback(
    async (deadline) => {
      const page = await unwrap(
        client.GET('/notifications/notifications/prompt_lib/{project_id}', {
          params: {
            path: { project_id: projectId },
            query: { limit: NOTIFICATIONS_PAGE_SIZE, offset: 0, sort_order: 'desc' },
          },
          signal: deadline,
        }),
      );
      return Array.isArray(page?.rows) ? page.rows : [];
    },
    () => offlineNotifications(projectId, NOTIFICATIONS_PAGE_SIZE),
    signal,
  );
}

export async function markAllSeen(projectId: ObjectId, client: ApiClient = sessionApiClient()): Promise<number> {
  const result = await unwrap(
    client.PUT('/notifications/notifications/prompt_lib/{project_id}', {
      params: { path: { project_id: projectId } },
      body: { ids: 'all', is_seen: true },
    }),
  );
  return typeof result?.updated === 'number' ? result.updated : 0;
}

/** Marks one notification seen (`markNotificationSeen`); true when the server accepted it. */
export async function markSeen(projectId: ObjectId, notificationId: ObjectId, client: ApiClient = sessionApiClient()): Promise<boolean> {
  const { response } = await client.PUT('/notifications/notification/prompt_lib/{project_id}/{notification_id}', {
    params: { path: { project_id: projectId, notification_id: notificationId } },
  });
  return response.ok;
}

/** The server answers an id that is not (or no longer) the caller's with this 400 text, not a 404. */
const NOT_FOUND_TEXT = /not found/i;

/**
 * Deletes one of the caller's notifications (`deleteNotification`, client
 * contract 1.3). The server records a `deleted` tombstone, so the row also
 * leaves the caller's other devices with their next `changes_since` sync.
 * True when it is gone: deleted now (204), or already gone (400 "Notification
 * is not found", the answer for an id that is not, or no longer, the caller's).
 * Throws an ApiError otherwise (no answer, 403, 5xx): the row stays.
 */
export async function deleteNotification(projectId: ObjectId, notificationId: ObjectId, client: ApiClient = sessionApiClient()): Promise<true> {
  if (!isObjectId(notificationId)) throw new Error('invalid notification id');
  const { error, response } = await client.DELETE('/notifications/notification/prompt_lib/{project_id}/{notification_id}', {
    params: { path: { project_id: projectId, notification_id: notificationId } },
  });
  if (response.ok) return true;
  const text = (error as { error?: unknown } | undefined)?.error;
  if (response.status === 400 && typeof text === 'string' && NOT_FOUND_TEXT.test(text)) return true;
  // Rethrow as the usual ApiError (status, code, Retry-After).
  return unwrap(Promise.resolve({ error, response })) as Promise<never>;
}

/** Deletes the listed notifications of the caller (`deleteNotifications`); one already gone is skipped. */
export async function deleteNotifications(projectId: ObjectId, ids: readonly ObjectId[], client: ApiClient = sessionApiClient()): Promise<void> {
  if (ids.length === 0) return;
  await unwrap(
    client.DELETE('/notifications/notifications/prompt_lib/{project_id}', {
      params: { path: { project_id: projectId } },
      body: { ids: [...ids] },
    }),
  );
}

/**
 * Deletes every notification the caller has now, also those the inbox has not loaded. By id, so
 * one that arrives meanwhile stays. Throws when the server refuses; what was deleted is gone then.
 */
export async function clearNotifications(projectId: ObjectId, client: ApiClient = sessionApiClient()): Promise<void> {
  for (let page = 0; page < CLEAR_MAX_PAGES; page += 1) {
    const listed = await unwrap(
      client.GET('/notifications/notifications/prompt_lib/{project_id}', {
        params: { path: { project_id: projectId }, query: { limit: CLEAR_PAGE_SIZE, offset: 0, sort_order: 'desc' } },
      }),
    );
    const ids = (Array.isArray(listed?.rows) ? listed.rows : []).map((row) => row.id);
    await deleteNotifications(projectId, ids, client);
    if (ids.length < CLEAR_PAGE_SIZE) return;
  }
}

/** Removes a dismissed row from the offline copy at once (its tombstone would do it on the next sync). */
export async function forgetNotification(db: Db | null, projectId: ObjectId, notificationId: ObjectId): Promise<void> {
  if (db === null) return;
  await db.run('DELETE FROM notifications WHERE project_id = ? AND id = ?', [projectId, notificationId]);
}

/**
 * Drops the row from every cached list of the project. A list fetch already
 * in flight is cancelled first: the server may have answered it before the
 * delete, and landing after this edit it would put the row back.
 */
export async function dropFromCache(queryClient: QueryClient, projectId: ObjectId, notificationId: ObjectId): Promise<void> {
  await queryClient.cancelQueries({ queryKey: [...queryKeys.notifications(projectId), 'list'] });
  queryClient.setQueriesData<Notification[]>({ queryKey: [...queryKeys.notifications(projectId), 'list'] }, (rows) =>
    Array.isArray(rows) ? rows.filter((row) => row.id !== notificationId) : rows,
  );
}

/**
 * Dismisses the notifications of one row: the server delete first (online only; a
 * failure leaves the row where it was), then the row leaves the cached list
 * and the offline copy, and the unseen count is read again.
 */
export function useDismissNotification(projectId: ObjectId | null) {
  const queryClient = useQueryClient();
  return async (ids: readonly ObjectId[]): Promise<boolean> => {
    const [only] = ids;
    if (projectId === null || only === undefined) return false;
    try {
      if (ids.length === 1) await deleteNotification(projectId, only);
      else await deleteNotifications(projectId, ids);
    } catch (error) {
      log.info('notification not dismissed', { error });
      return false;
    }
    for (const id of ids) {
      await dropFromCache(queryClient, projectId, id);
      await forgetNotification(offlineStore.get(), projectId, id).catch((error: unknown) =>
        log.warn('dismissed notification kept offline until the next sync', { error }),
      );
    }
    void queryClient.invalidateQueries({ queryKey: [...queryKeys.notifications(projectId), 'unseen'] });
    return true;
  };
}

export function useUnseenCount(projectId: ObjectId | null) {
  return useQuery({
    queryKey: [...queryKeys.notifications(projectId), 'unseen'],
    enabled: projectId !== null,
    queryFn: ({ signal }) => fetchUnseenCount(requireId(projectId), sessionApiClient(), signal),
  });
}

export function useNotifications(projectId: ObjectId | null) {
  return useQuery({
    queryKey: [...queryKeys.notifications(projectId), 'list'],
    enabled: projectId !== null,
    queryFn: ({ signal }) => fetchNotifications(requireId(projectId), sessionApiClient(), signal),
  });
}

export function useInvalidateNotifications(projectId: ObjectId | null) {
  const queryClient = useQueryClient();
  return () => {
    if (projectId !== null) void queryClient.invalidateQueries({ queryKey: queryKeys.notifications(projectId) });
  };
}

/** A pushed notification frame (`notifications_notify`), validated at the boundary. */
export const NotificationFrameSchema = z.looseObject({
  id: objectIdSchema,
  is_seen: z.boolean(),
  // null is a platform notification that names no project (client contract 2.0).
  project_id: projectOrPlatformIdSchema,
  // Read leniently: a later contract may add a value (see notificationScope).
  scope: z.string().max(32).optional(),
  event_type: z.string().min(1).max(200),
});

export type NotificationScope = 'platform' | 'project';

/**
 * A notification's scope (client contract 1.75, ADR-0058 E11.5a, issue 2485):
 * `platform` names no project (a token about to expire, a security signal for
 * a central auditor), `project` is about `project_id`. A known `scope` wins; an
 * unknown value or none falls back to `project_id`, where null is a platform
 * notification.
 */
export function notificationScope(row: { scope?: string | undefined; project_id?: ObjectId | null | undefined }): NotificationScope {
  if (row.scope === 'platform' || row.scope === 'project') return row.scope;
  return typeof row.project_id === 'string' ? 'project' : 'platform';
}

/** Human label for a notification's `event_type` (`agent_finished` → "Agent finished"). */
export function notificationTitle(eventType: string): string {
  const words = eventType.replace(/[_.-]+/g, ' ').trim();
  return words === '' ? 'Notification' : words.charAt(0).toUpperCase() + words.slice(1);
}
