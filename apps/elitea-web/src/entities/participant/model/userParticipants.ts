/**
 * The members of a project, as people who can join a chat.
 *
 * The server pages this list (20 rows when no `limit` is sent) and searches
 * the whole of it by name and e-mail address (issue 4456). So the list reads
 * one page, a search is the server's, and `readAll` reads every member for the
 * one action that needs them all ("Whole team").
 */
import { useCallback, useMemo } from 'react';

import { getUserListQueryKey, useUserList, userList } from '@/shared/api/generated/admin/admin';
import type { UserRecord } from '@/shared/api/generated/model';
import { unwrapListPage } from '@/shared/api/unwrap';
import { useDebounce } from '@/shared/lib/useDebounce';

/** The rows the list reads. More people than this are found by the search. */
const USER_PAGE_SIZE = 100;
/** The largest page the endpoint serves. */
const READ_ALL_PAGE_SIZE = 1000;
/** The longest search the endpoint takes. */
const SEARCH_MAX_LENGTH = 100;
const SEARCH_DEBOUNCE_MS = 300;

export interface UseUserParticipantsParams {
  readonly projectId: string | undefined;
  readonly query?: string;
  readonly enabled?: boolean;
}

export interface UserParticipantsResult {
  readonly rows: readonly UserRecord[];
  /** Everyone who matches, on the page or not. */
  readonly total: number;
  /** More people match than `rows` holds. */
  readonly hasMore: boolean;
  /** Every member of the project, whatever the search is. */
  readonly readAll: () => Promise<readonly UserRecord[]>;
  readonly isLoading: boolean;
  readonly isFetching: boolean;
  readonly isError: boolean;
  readonly error: unknown;
}

function matchesQuery(user: UserRecord, query: string): boolean {
  if (query === '') return true;
  const needle = query.toLowerCase();
  return user.name.toLowerCase().includes(needle) || user.email.toLowerCase().includes(needle);
}

/** One page after another: the next one is read only when this one did not reach the end. */
async function readMembers(projectId: string, offset = 0): Promise<readonly UserRecord[]> {
  const { rows, total } = unwrapListPage<UserRecord>(await userList(projectId, { limit: READ_ALL_PAGE_SIZE, offset }), 'userParticipants');
  const next = offset + rows.length;
  return rows.length === 0 || next >= total ? rows : [...rows, ...(await readMembers(projectId, next))];
}

export function useUserParticipants(params: UseUserParticipantsParams): UserParticipantsResult {
  const { projectId, query, enabled = true } = params;
  const typed = query?.trim() ?? '';
  const search = useDebounce(typed, SEARCH_DEBOUNCE_MS).slice(0, SEARCH_MAX_LENGTH);
  // The rows of the last search stay while the next one is read, never those of another project.
  const [listKey] = getUserListQueryKey(projectId ?? '');
  const listQuery = useUserList(projectId ?? '', { limit: USER_PAGE_SIZE, ...(search === '' ? {} : { search }) }, {
    // Non-EMPTY, not merely non-`undefined` — same gate, same reason as
    // `toolkitParticipants.ts`: `useRecommendations` passes its
    // `safeProjectId` (`projectId ?? ''`) straight through, so an
    // unresolved project would request `/console/users/default/` with no
    // project in the path.
    query: { enabled: enabled && projectId !== undefined && projectId !== '', placeholderData: (previous, query) => (query?.queryKey[0] === listKey ? previous : undefined) },
  });
  // The rows are the answer to another search until this one's arrives.
  const isAnswering = listQuery.isPlaceholderData || search !== typed.slice(0, SEARCH_MAX_LENGTH);

  const readAll = useCallback(() => (projectId === undefined ? Promise.resolve([]) : readMembers(projectId)), [projectId]);

  return useMemo<UserParticipantsResult>(() => {
    const page = listQuery.data === undefined ? { rows: [], total: 0 } : unwrapListPage<UserRecord>(listQuery.data, 'userParticipants');
    // Narrowed here too, so the list follows the typing while the server answers.
    const rows = page.rows.filter((user) => matchesQuery(user, typed));
    return {
      rows,
      total: isAnswering ? rows.length : page.total,
      hasMore: !isAnswering && page.total > page.rows.length,
      readAll,
      isLoading: listQuery.isLoading || (isAnswering && rows.length === 0),
      isFetching: listQuery.isFetching,
      isError: listQuery.isError,
      error: listQuery.error,
    };
  }, [listQuery.data, listQuery.isLoading, listQuery.isFetching, listQuery.isError, listQuery.error, typed, isAnswering, readAll]);
}
