/**
 * State, data and write handlers for `pages/admin/Users.tsx` (unit A14).
 *
 * Split out of the page for the same reason `features/settings`'s users tab is
 * split: the page component stays a render, and the branching that decides
 * WHICH controls exist lives in one place instead of being spread across four
 * near-identical ternaries in JSX.
 *
 * The `undefined`-means-absent convention is deliberate: `AdminUsersTable`
 * renders no control at all for a handler it was not given, so "this tab has no
 * delete" and "this user may not delete" collapse into one representation and
 * cannot disagree with each other.
 */
import { useCallback, useMemo, useState } from 'react';

import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

import type { AdminUserRowActions } from './AdminUsersTable';
import type { AdminReason } from './adminDangerousAction';
import { useAdminDeepLink } from './adminDeepLink';
import { ADMIN_ACTION, ADMIN_ITEM } from './adminItemIds';
import { useAdminConsole } from './api/adminConsoleApi';
import { useAdminWritable } from './adminWriteAccess';
import { downloadCsv, fetchAllPages } from './adminCsv';
import { buildAdminUsersCsv } from './adminUsersCsv';
import { useAdminUserDangerousActions, type AdminUserDangerousDialog } from './useAdminUserDangerousActions';
import { useAdministrationRoles, type AdministrationRole } from './api/adminRoleOptionsApi';
import { useClampOffset } from './useAdminListUrlState';
import {
  fetchAdminUsersPage,
  useAdminUsers,
  type AdminUserRow,
  type AdminUsersPage,
  type AdminUserType,
} from './api/adminUsersApi';

/** Tab index → the `user_type` the server filters on. */
const USER_TYPES: readonly AdminUserType[] = ['platform', 'system'];
export const ADMIN_USERS_PAGE_SIZE = 20;

/** No roles while the roles API has not answered (the picker then lists what each person holds). */
const NO_ROLES: readonly AdministrationRole[] = [];

export interface AdminUsersPageState {
  readonly activeTab: number;
  readonly isSystemTab: boolean;
  readonly search: string;
  readonly offset: number;
  readonly sortField: string;
  readonly sortDirection: 'asc' | 'desc';
  readonly selectedIds: string[];
  /** The dangerous action waiting for its confirmation (ADR-0059 R3.8b). */
  readonly dangerous: AdminUserDangerousDialog | undefined;
  readonly errorMessage: string;
  /** The user whose activity drawer is open, or `null` when it is closed. */
  readonly activityUser: AdminUserRow | null;

  readonly rows: readonly AdminUserRow[];
  readonly total: number;
  readonly counts: { readonly platform: number; readonly system: number };
  readonly isFetching: boolean;
  readonly isError: boolean;
  /** What the failed listing says: the server's refusal, or that it failed. */
  readonly loadErrorMessage: string;
  /** Asks for the list again after a failure. */
  readonly onRetry: () => void;
  readonly isDeleting: boolean;
  readonly isExporting: boolean;
  readonly pendingIds: ReadonlySet<string>;

  /** The administration roles of the mode, from the roles API (ADR-0059 R0.8c). */
  readonly roleOptions: readonly AdministrationRole[];
  /** The roles list (needs `configuration.roles.permissions.view`) could not be read. */
  readonly rolesUnavailable: boolean;

  readonly onTabChange: (event: unknown, next: number) => void;
  readonly onSearchChange: (value: string) => void;
  readonly onSort: (field: string, direction: 'asc' | 'desc') => void;
  readonly onOffset: (offset: number) => void;
  readonly onDismissError: () => void;
  readonly onRequestDelete: (ids: string[]) => void;
  readonly onCancelDangerous: () => void;
  readonly onConfirmDangerous: (reason: AdminReason) => void;
  /**
   * Activity is a READ over the audit endpoints, so it is not part of the
   * `undefined`-means-absent set below: it exists on both tabs and whatever the
   * admin-panel config advertises. The server authorises the read itself.
   */
  readonly onCloseActivity: () => void;
  /** Downloads every row the current tab + search select, as CSV. */
  readonly onExport: () => void;

  /** `undefined` ⇒ the control is not rendered on this tab / for this user. */
  readonly onSelectionChange: ((ids: string[]) => void) | undefined;
  /**
   * The per-row controls, as one MEMOISED object — `AdminUsersTable` is
   * `memo`'d and derives its columns from this, so a fresh literal per render
   * would defeat both. Grouped rather than passed flat because the table's
   * props reached the §3.5 budget of 12 when activity became live.
   */
  readonly rowActions: AdminUserRowActions;
}

/**
 * Extracted from the hook rather than inlined: the three in-flight checks push
 * `useAdminUsersPage` past the repo's complexity budget on their own, and they
 * are pure input → Set with nothing hook-shaped about them.
 */
/**
 * The three `data`-derived fields, defaulted in one place. Extracted for the
 * same reason as `collectPendingIds`: six `?.`/`??` links inline push the hook
 * past the complexity budget, and an un-resolved query defaulting to
 * "empty page, zero counts" is a fact about the RESPONSE, not about the hook.
 */
/**
 * The reserved break-glass account (ADR-0059 decision 5). The server's Users
 * listing already leaves it out (R2.6b, the system-user predicate); the page
 * drops it too (matched without regard to case, as the server does), so a
 * server that has not caught up does not list it here.
 * Access is the one page that shows it (R3.9c, issue 2616).
 */
const RESERVED_BREAK_GLASS_EMAIL = 'break-glass@centry.user';

function readListing(data: AdminUsersPage | undefined): {
  rows: readonly AdminUserRow[];
  total: number;
  counts: { readonly platform: number; readonly system: number };
} {
  const all = data?.rows ?? [];
  const rows = all.filter((row) => row.email.toLowerCase() !== RESERVED_BREAK_GLASS_EMAIL);
  // A server that still lists it counts it as a platform user (it matches no
  // system-user pattern): take it out of the total and that count too.
  const hidden = all.length - rows.length;
  const counts = data?.counts ?? { platform: 0, system: 0 };
  return {
    rows,
    total: Math.max(0, (data?.total ?? 0) - hidden),
    counts: { ...counts, platform: Math.max(0, counts.platform - hidden) },
  };
}

/** A 403 is a refusal, not a failure: a narrow-role holder who types this URL is told so (R0.16). */
function listingErrorMessage(error: unknown): string {
  if (error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 403) {
    return t('pages.admin.users.error.forbidden', 'You do not have the permission to see the users.');
  }
  return t('pages.admin.users.error.load', 'Failed to load users.');
}

interface InFlight<TVariables> {
  readonly isPending: boolean;
  readonly variables: TVariables | undefined;
}

function collectPendingIds(
  role: InFlight<{ userId: string }>,
  suspend: InFlight<{ userId: string }>,
  remove: InFlight<readonly string[]>,
): ReadonlySet<string> {
  const pending = new Set<string>();
  if (role.isPending && role.variables) pending.add(role.variables.userId);
  if (suspend.isPending && suspend.variables) pending.add(suspend.variables.userId);
  if (remove.isPending && remove.variables) remove.variables.forEach((id) => pending.add(id));
  return pending;
}

export function useAdminUsersPage(): AdminUsersPageState {
  const [activeTab, setActiveTab] = useState(0);
  const [search, setSearch] = useState('');
  const [offset, setOffset] = useState(0);
  const [sortField, setSortField] = useState('name');
  const [sortDirection, setSortDirection] = useState<'asc' | 'desc'>('asc');
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [errorMessage, setErrorMessage] = useState('');
  const [activityUser, setActivityUser] = useState<AdminUserRow | null>(null);
  const [isExporting, setIsExporting] = useState(false);

  const isSystemTab = activeTab === 1;
  const userType = USER_TYPES[activeTab] ?? 'platform';

  // At `read` the controls are disabled (R3.4b, issue 2613), and the picker
  // lists only what each person holds.
  const access = useAdminWritable(ADMIN_ITEM.users);
  const managesUsers = useAdminConsole().holdsAction(ADMIN_ACTION.usersManage) === true;
  const rolesQuery = useAdministrationRoles({ enabled: access.writable && managesUsers });

  const listQuery = useAdminUsers({
    limit: ADMIN_USERS_PAGE_SIZE,
    offset,
    search: search || undefined,
    userType,
    sortBy: sortField,
    sortOrder: sortDirection,
  });

  const listing = useMemo(() => readListing(listQuery.data), [listQuery.data]);
  useClampOffset(
    listQuery.data !== undefined,
    { offset, pageSize: ADMIN_USERS_PAGE_SIZE, shown: listing.rows.length, total: listing.total },
    setOffset,
  );
  const onDeleted = useCallback((ids: readonly string[]) => {
    setSelectedIds((previous) => previous.filter((id) => !ids.includes(id)));
  }, []);
  const clearError = useCallback(() => setErrorMessage(''), []);
  const dangerous = useAdminUserDangerousActions({
    rows: listing.rows,
    onStart: clearError,
    onError: setErrorMessage,
    onDeleted,
  });
  const { deleteUsers, setAdminRole, suspendUser } = dangerous;

  /**
   * Rows with a mutation in flight. Read from react-query's `variables` (the
   * in-flight input) rather than tracked separately, so it cannot drift.
   */
  const pendingIds = useMemo(
    () =>
      collectPendingIds(
        { isPending: setAdminRole.isPending, variables: setAdminRole.variables },
        { isPending: suspendUser.isPending, variables: suspendUser.variables },
        { isPending: deleteUsers.isPending, variables: deleteUsers.variables?.userIds },
      ),
    [
      setAdminRole.isPending,
      setAdminRole.variables,
      suspendUser.isPending,
      suspendUser.variables,
      deleteUsers.isPending,
      deleteUsers.variables,
    ],
  );

  /**
   * A rejected write must SAY so. The reference page swallows every failure
   * ("Silent error handling"), which is how a 403 reads as "nothing happened".
   */
  const reportFailure = useCallback((fallback: string, error: unknown) => {
    setErrorMessage(error instanceof Error && error.message ? error.message : fallback);
  }, []);

  const onTabChange = useCallback((_event: unknown, next: number) => {
    setActiveTab(next);
    setOffset(0);
    setSearch('');
    setSelectedIds([]);
    setErrorMessage('');
  }, []);

  const onSearchChange = useCallback((value: string) => {
    setSearch(value);
    setOffset(0);
    setSelectedIds([]);
  }, []);

  // A hit of the command palette opens the list already searched (issue 4202).
  useAdminDeepLink(({ q }) => {
    if (q !== '') onSearchChange(q);
  });

  const onSort = useCallback((field: string, direction: 'asc' | 'desc') => {
    setSortField(field);
    setSortDirection(direction);
    setOffset(0);
  }, []);

  const onOffset = useCallback((next: number) => {
    setOffset(next);
    setSelectedIds([]);
  }, []);

  const handleOpenActivity = useCallback((user: AdminUserRow) => setActivityUser(user), []);

  /**
   * Export. CSV rather than the reference's .xlsx — see `adminUsersCsv.ts` for
   * why the format differs. A failure is REPORTED, not swallowed: the reference
   * catches and discards it, so a 403 there looks like a click that did nothing.
   */
  const onExport = useCallback(() => {
    setErrorMessage('');
    setIsExporting(true);
    void (async () => {
      try {
        const { rows, truncated } = await fetchAllPages((limit, offset) =>
          fetchAdminUsersPage({
            limit,
            offset,
            search: search || undefined,
            userType,
            sortBy: sortField,
            sortOrder: sortDirection,
          }),
        );
        downloadCsv(`users-${userType}.csv`, buildAdminUsersCsv(rows));
        // A capped walk still downloads — but silently, a short file is
        // indistinguishable from a complete one, so it has to SAY so.
        if (truncated) {
          setErrorMessage(
            // `rows`, not `count`: i18next reads `count` as a plural selector
            // and would look for `_one`/`_other` keys this bundle has not got.
            t(
              'pages.admin.users.export.truncated',
              'The export was capped: the file holds the first {{rows}} users, not the whole list.',
              { rows: rows.length },
            ),
          );
        }
      } catch (error) {
        reportFailure(t('pages.admin.users.error.export', 'Failed to export the user list.'), error);
      } finally {
        setIsExporting(false);
      }
    })();
  }, [search, userType, sortField, sortDirection, reportFailure]);

  // System users are the platform's own service accounts: the legacy runtime
  // offered no role, suspend or delete control for them, and neither does this
  // port.
  const writable = !isSystemTab;

  const { onRequestRoles, onToggleSuspended, onRequestDelete } = dangerous;
  const rowActions = useMemo<AdminUserRowActions>(
    () => ({
      onSetAdminRoles: writable ? onRequestRoles : undefined,
      onToggleSuspended: writable ? onToggleSuspended : undefined,
      onDelete: writable ? onRequestDelete : undefined,
      // Not gated on `writable`: activity is a READ, so it exists on the
      // system tab and for an operator with no write permissions. The server
      // authorises the audit query itself.
      onOpenActivity: handleOpenActivity,
    }),
    [writable, onRequestRoles, onToggleSuspended, onRequestDelete, handleOpenActivity],
  );

  return {
    activeTab,
    isSystemTab,
    search,
    offset,
    sortField,
    sortDirection,
    selectedIds: isSystemTab ? [] : selectedIds,
    dangerous: dangerous.dialog,
    errorMessage,
    activityUser,

    rows: listing.rows,
    total: listing.total,
    counts: listing.counts,
    isFetching: listQuery.isFetching,
    isError: listQuery.isError,
    loadErrorMessage: listingErrorMessage(listQuery.error),
    onRetry: () => void listQuery.refetch(),
    isDeleting: deleteUsers.isPending,
    isExporting,
    pendingIds,

    roleOptions: rolesQuery.data ?? NO_ROLES,
    rolesUnavailable: rolesQuery.isError,

    onTabChange,
    onSearchChange,
    onSort,
    onOffset,
    onDismissError: useCallback(() => setErrorMessage(''), []),
    onRequestDelete,
    onCancelDangerous: dangerous.onCancel,
    onConfirmDangerous: dangerous.onConfirm,
    onCloseActivity: useCallback(() => setActivityUser(null), []),
    onExport,

    onSelectionChange: writable ? setSelectedIds : undefined,
    rowActions,
  };
}
