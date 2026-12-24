import { requireId } from '@/api/ids';
import { useEffect, useRef } from 'react';

import { useInfiniteQuery, type InfiniteData } from '@tanstack/react-query';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { unwrap } from '@/api/errors';
import type { ConversationSummary, ListKind } from '@/db/repo';
import { LOCAL_WORK_SOURCE } from '@/features/localWork/model';
import { queryKeys } from '@/api/queries/keys';
import { syncManager } from '@/sync/appSync';
import { useDeviceCopy } from '@/api/queries/deviceCopy';
import { offlineConversationRows, readWithFallback } from '@/sync/offlineReads';
import type { ObjectId } from '@/api/ids';

/** A list row as any supported server sends it (`is_pinned` is absent on a 1.3 server; see src/db/repo.ts). */
export type { ConversationSummary };

export const CONVERSATIONS_PAGE_SIZE = 30;

export interface ConversationPage {
  rows: ConversationSummary[];
  total: number;
  offset: number;
  /** Read from the encrypted offline store because the workspace did not answer. */
  offline?: boolean;
}

/**
 * One page of the caller's own conversations in a project, newest first.
 * When the workspace does not answer and the offline store is open, the page
 * comes from the store instead (`offline: true`).
 */
export async function fetchConversationPage(
  projectId: ObjectId,
  offset: number,
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
  kind: ListKind = 'chat',
): Promise<ConversationPage> {
  const online = await readWithFallback<{ page: { rows?: ConversationSummary[]; total?: number } | undefined } | ConversationPage>(
    async (deadline) => ({
      page: await unwrap(
        client.GET('/elitea_core/conversations/prompt_lib/{project_id}', {
          params: {
            path: { project_id: String(projectId) },
            // The Chats listing leaves Local work threads out unless asked for by name.
            query: { mine: true, limit: CONVERSATIONS_PAGE_SIZE, offset, ...(kind === 'local_work' ? { source: LOCAL_WORK_SOURCE } : {}) },
          },
          signal: deadline,
        }),
      ),
    }),
    async () => {
      const stored = await offlineConversationRows(projectId, offset, CONVERSATIONS_PAGE_SIZE, undefined, kind);
      return stored === null ? null : { ...stored, offset, offline: true };
    },
    { signal },
  );
  if (!('page' in online)) return online;
  const page = online.page;
  // Online again: bring the offline copy up to date in the background.
  if (offset === 0) syncManager.requestSync(projectId);
  const rows = Array.isArray(page?.rows) ? page.rows : [];
  const total = typeof page?.total === 'number' ? page.total : rows.length;
  return { rows, total, offset };
}

/** Offset of the next page, or undefined when the listing is exhausted. */
export function nextConversationOffset(last: ConversationPage): number | undefined {
  const next = last.offset + last.rows.length;
  if (last.rows.length === 0 || next >= last.total) return undefined;
  return next;
}

/**
 * Whether the pages' offsets no longer point where the server's rows are
 * (issue 3030): rows an earlier page carried were deleted or archived on
 * another device, so a later page reports a lower total and the rows behind
 * them moved up past its offset, out of reach; or a page came back empty
 * while its total still lies above its offset. Offline pages are left out:
 * the store and the workspace count differently.
 */
export function conversationPagesAreStale(pages: readonly ConversationPage[] | undefined): boolean {
  let total: number | undefined;
  for (const page of pages ?? []) {
    if (page.offline === true) continue;
    if (total !== undefined && page.total < total) return true;
    if (page.rows.length === 0 && page.total > page.offset) return true;
    total = page.total;
  }
  return false;
}

/**
 * Refetches every page, from offset 0, once per stale episode: pages that
 * are still stale after that one refetch (a server whose total and rows
 * disagree), or a refetch that failed, are left alone until the pages stop
 * being stale, so the list never refetches in a loop.
 */
function useRefetchStalePages(query: {
  readonly data: InfiniteData<ConversationPage, unknown> | undefined;
  readonly isFetching: boolean;
  readonly isError: boolean;
  readonly isPlaceholderData: boolean;
  readonly refetch: () => Promise<unknown>;
}): void {
  const stale = !query.isPlaceholderData && conversationPagesAreStale(query.data?.pages);
  const attempted = useRef(false);
  const { isFetching, isError, refetch } = query;
  useEffect(() => {
    if (!stale) {
      attempted.current = false;
      return;
    }
    if (isFetching || isError || attempted.current) return;
    attempted.current = true;
    void refetch();
  }, [stale, isFetching, isError, refetch]);
}

/**
 * Flattens pages, dropping rows a later page repeats (a conversation created
 * while paging shifts the offsets by one).
 */
export function flattenConversationPages(pages: readonly ConversationPage[] | undefined): ConversationSummary[] {
  const seen = new Set<string>();
  const out: ConversationSummary[] = [];
  for (const page of pages ?? []) {
    for (const row of page.rows) {
      if (seen.has(row.id)) continue;
      seen.add(row.id);
      out.push(row);
    }
  }
  return out;
}

/**
 * The saved first page as react-query placeholder data (DEF-R5): an offline
 * cold start shows the list at once while the workspace is asked (stale while
 * revalidate). It is not flagged `offline`; the notice appears only when the
 * workspace then fails to answer.
 */
export function savedFirstPage(
  saved: { rows: ConversationSummary[]; total: number } | null,
): InfiniteData<ConversationPage, number> | undefined {
  if (saved === null || saved.rows.length === 0) return undefined;
  return { pages: [{ rows: saved.rows, total: saved.total, offset: 0 }], pageParams: [0] };
}

/**
 * The caller's Local work threads (desktop agent threads): the same paging, its own cache key
 * and saved copy. Only fetched once `enabled` (the Local work filter is open).
 */
export function useLocalWorkConversations(projectId: ObjectId | null, enabled: boolean) {
  const on = enabled && projectId !== null;
  const saved = useDeviceCopy(queryKeys.localWork(projectId), on, () =>
    offlineConversationRows(requireId(projectId), 0, CONVERSATIONS_PAGE_SIZE, undefined, 'local_work'),
  );
  const query = useInfiniteQuery({
    queryKey: queryKeys.localWork(projectId),
    enabled: on,
    placeholderData: savedFirstPage(saved),
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) => fetchConversationPage(requireId(projectId), pageParam, sessionApiClient(), signal, 'local_work'),
    getNextPageParam: nextConversationOffset,
  });
  useRefetchStalePages(query);
  return query;
}

export function useConversations(projectId: ObjectId | null) {
  const saved = useDeviceCopy(queryKeys.conversations(projectId), projectId !== null, () =>
    offlineConversationRows(requireId(projectId), 0, CONVERSATIONS_PAGE_SIZE),
  );
  const query = useInfiniteQuery({
    queryKey: queryKeys.conversations(projectId),
    enabled: projectId !== null,
    placeholderData: savedFirstPage(saved),
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      fetchConversationPage(requireId(projectId), pageParam, sessionApiClient(), signal),
    getNextPageParam: nextConversationOffset,
  });
  useRefetchStalePages(query);
  return query;
}
