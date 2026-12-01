/**
 * The reads of Admin › Security › Access history (ADR-0059 decision 8; R3.17,
 * issue 2621). Both operations come from orval:
 *
 *  - `listAdministrationRoleHistory`: role changes, elevations and central
 *    overrides in one list, newest first, paged by the server's cursor;
 *  - `listAdministrationRoleHolders`: the people who hold an administration
 *    role, as choices of the person filter. A caller who reads the history
 *    reads this list too (both are gated on `access.roles.view`).
 */
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';

import { listAdministrationRoleHistory, listAdministrationRoleHolders } from '@/shared/api/generated/admin/admin';
import type {
  AdministrationAccessHistoryEntry,
  AdministrationRoleHistory,
  ListAdministrationRoleHistoryParams,
} from '@/shared/api/generated/model';

/** How many entries one page asks for. */
const ACCESS_HISTORY_PAGE = 50;

const KEY = ['admin', 'access-history'] as const;

/** The kinds of entry the server tells apart. */
export type AccessHistoryKind = AdministrationAccessHistoryEntry['kind'];

/** What the page filters on; an empty string filters nothing. */
export interface AccessHistoryFilters {
  /** A user id, as the select holds it. */
  readonly person: string;
  readonly kind: AccessHistoryKind | '';
  /** Calendar days, `yyyy-mm-dd`, both inside the period. */
  readonly from: string;
  readonly to: string;
}

export const NO_ACCESS_HISTORY_FILTERS: AccessHistoryFilters = { person: '', kind: '', from: '', to: '' };

/** The start of a calendar day in the viewer's time zone, `days` days after it. */
function dayStart(day: string, days: number): Date {
  const [year = 0, month = 1, date = 1] = day.split('-').map(Number);
  // From midnight, so the time stays midnight; `setFullYear` rolls an overflow
  // into the next month or year, and takes a year under 100 as it is.
  const at = new Date(2000, 0, 1);
  at.setFullYear(year, month - 1, date + days);
  return at;
}

/** A period that ends before it starts: the server refuses it, so it is not asked. */
export function reversedPeriod(filters: AccessHistoryFilters): boolean {
  return filters.from !== '' && filters.to !== '' && filters.from > filters.to;
}

/**
 * The query of one page. `to` is the start of the day after the last one,
 * since the server's `to` is the first instant outside the period.
 */
export function accessHistoryParams(
  filters: AccessHistoryFilters,
  cursor: string | undefined,
): ListAdministrationRoleHistoryParams {
  return {
    limit: ACCESS_HISTORY_PAGE,
    ...(filters.person === '' ? {} : { user_id: Number(filters.person) }),
    ...(filters.kind === '' ? {} : { kind: filters.kind }),
    ...(filters.from === '' ? {} : { from: dayStart(filters.from, 0).toISOString() }),
    ...(filters.to === '' ? {} : { to: dayStart(filters.to, 1).toISOString() }),
    ...(cursor === undefined ? {} : { cursor }),
  };
}

/** The history under `filters`, newest first, one page at a time. */
export function useAccessHistory(filters: AccessHistoryFilters) {
  return useInfiniteQuery({
    queryKey: [...KEY, 'pages', filters],
    enabled: !reversedPeriod(filters),
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam, signal }): Promise<AdministrationRoleHistory> => {
      const response = await listAdministrationRoleHistory(accessHistoryParams(filters, pageParam), { signal });
      // eliteaFetch rejects every non-2xx; the check keeps the error bodies
      // of the generated union out of the type.
      if (response.status !== 200 || !Array.isArray(response.data.rows)) {
        throw new Error('access history: the server answered with an unrecognised body');
      }
      return response.data;
    },
    getNextPageParam: (last) => last.next_cursor ?? undefined,
  });
}

/** One person the history can be filtered to. */
export interface AccessHistoryPerson {
  readonly id: number;
  readonly label: string;
}

/** The holders of administration roles; empty while unknown or unreadable. */
export function useAccessHistoryHolders(): readonly AccessHistoryPerson[] {
  const query = useQuery({
    queryKey: [...KEY, 'holders'],
    queryFn: async ({ signal }) => {
      const response = await listAdministrationRoleHolders({ signal });
      if (response.status !== 200) throw new Error('access history: the role holders could not be read');
      return response.data;
    },
  });
  return (query.data?.rows ?? []).map((holder) => ({ id: holder.user_id, label: holder.name || holder.email }));
}
