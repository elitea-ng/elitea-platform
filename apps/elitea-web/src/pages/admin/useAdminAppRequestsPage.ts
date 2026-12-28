/**
 * State, data and write handlers for `pages/admin/AppRequests.tsx` (unit A14).
 *
 * Split out of the page for the same reason `useAdminProjectsPage` is: the page
 * component stays a render, and the branching that decides WHICH controls exist
 * lives in one place.
 *
 * ## Paging, sorting and filtering are SERVER-side here
 *
 * The opposite call from `useAdminSchedulesPage`, and for a reason that is about
 * the table rather than about taste: `centry.moderation_state` grows with every
 * user who ever asked for anything, across every tenant, while
 * `centry.schedule` is a platform table with tens of rows. The endpoint pages in
 * the legacy runtime and in the Go handler alike, so the page that pages must
 * also let the server sort — a client-side sort over one page reorders that
 * page only, which reads as a working sort and is not one.
 *
 * ## The issue-type filter
 *
 * The queue is issue-type-agnostic by design (any client may `POST` any
 * `issue_type` label — `internal/api/v2/moderation/requests.go`'s header),
 * so unlike `status` there is no enum to draw options from. Two consequences:
 *
 *  - The filter's OPTIONS come from a second, separate query
 *    (`issueTypeOptionsQuery` below) that asks for a sample of rows across
 *    every status with no `issueType` filter of its own. Deriving them from
 *    `listQuery`'s rows instead would be self-defeating: the moment an
 *    operator picks a type, that query narrows to ONLY that type, and the
 *    option list built from its rows would collapse to the one thing already
 *    selected — an operator could select a type but never discover another.
 *  - That sample is bounded (the server caps `limit` at 100), so on a queue
 *    with more distinct issue-type labels than fit in the most recent 100
 *    rows, an old or rare label may not appear as an option. The active
 *    filter value is always unioned back in, so a deep link naming one still
 *    selects correctly even when the sample does not happen to contain it.
 *
 * ## Deep-linking is a plain URL read/replace, not TanStack Router's search API
 *
 * That machinery exists (`useSearch({ strict: false })` / `useNavigate()`,
 * as `pages/settings/Users.tsx` uses for `inviteUsers`), but its convention
 * in this app — stated in `features/agents/model/useAgentEditorUrlSync.ts`'s
 * header — is that a route's search params are owned by that route's OWN
 * generated `Route` object. `pages/admin/router.tsx` declares no
 * `validateSearch` for any of its eleven routes, a fact
 * `__tests__/testRouter.tsx` states outright and relies on by not mounting a
 * router at all. Wiring this one page into that machinery would mean adding
 * `validateSearch` to `appRequestsRoute` and mounting a router in its tests —
 * a change to the route tree, out of this filter's scope. Reading/writing
 * `window.location` directly gets the same shareable-link outcome (the URL
 * carries the filter, a reload restores it) without it.
 */
import { useCallback, useMemo, useState } from 'react';

import { t } from '@/shared/i18n';

import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';
import { useClampOffset } from './useAdminListUrlState';
import {
  failureReason,
  useAdminAppRequests,
  useDecideAppRequest,
  type AppRequestRow,
  type AppRequestStatus,
  type AppRequestsPage,
} from './api/adminAppRequestsApi';

export const ADMIN_APP_REQUESTS_PAGE_SIZE = 20;

/** The `issue_type` of a request for a new project (the server's `ProjectRequestIssueType`). */
const PROJECT_REQUEST_ISSUE_TYPE = 'Project Request';

/**
 * The size of the unfiltered sample the issue-type filter's OPTIONS are drawn
 * from — the server's own maximum `limit` (`paginationParams` in
 * `requests.go`), not a number chosen for this page.
 */
const ISSUE_TYPE_SAMPLE_SIZE = 100;

/** The query-string parameter the issue-type filter deep-links through. */
const ISSUE_TYPE_URL_PARAM = 'issue_type';

/** The status filter's four positions. `all` sends no `status` parameter. */
export type AppRequestStatusFilter = AppRequestStatus | 'all';

/** Reads the deep-linked issue-type filter from the current URL, if any. */
function readIssueTypeFromLocation(): string {
  if (typeof window === 'undefined') return '';
  return new URLSearchParams(window.location.search).get(ISSUE_TYPE_URL_PARAM) ?? '';
}

/**
 * Mirrors `issueType` into the URL bar without navigating — `replaceState`,
 * not `pushState`, so picking a filter does not fill the back button with one
 * history entry per keystroke-equivalent change. Every other query param on
 * the URL is preserved; only this one is added, changed or removed.
 */
function writeIssueTypeToLocation(issueType: string): void {
  if (typeof window === 'undefined') return;
  const params = new URLSearchParams(window.location.search);
  if (issueType) {
    params.set(ISSUE_TYPE_URL_PARAM, issueType);
  } else {
    params.delete(ISSUE_TYPE_URL_PARAM);
  }
  const query = params.toString();
  const nextUrl = `${window.location.pathname}${query ? `?${query}` : ''}${window.location.hash}`;
  window.history.replaceState(window.history.state, '', nextUrl);
}

export interface AdminAppRequestsPageState {
  readonly search: string;
  readonly statusFilter: AppRequestStatusFilter;
  readonly offset: number;
  readonly sortField: string;
  readonly sortDirection: 'asc' | 'desc';

  /** `''` ⇒ no filter — every issue type shows. */
  readonly issueTypeFilter: string;
  /** The distinct issue-type labels to offer, sorted. See this module's header for how they are sourced. */
  readonly issueTypeOptions: readonly string[];

  readonly rows: readonly AppRequestRow[];
  readonly total: number;
  readonly isFetching: boolean;
  readonly isError: boolean;
  /** Asks for the queue again after a failure. */
  readonly onRetry: () => void;
  /** The server's own words when the queue read is refused. */
  readonly unavailableReason: string | undefined;
  /** Ids whose decision is in flight — their per-row controls are disabled. */
  readonly pendingIds: ReadonlySet<string>;
  readonly errorMessage: string;
  readonly savedMessage: string;

  /** The request the reject dialog is open for, or `null`. */
  readonly rejecting: AppRequestRow | null;
  /** The Project Request the approve dialog is open for, or `null`. */
  readonly approvingProject: AppRequestRow | null;

  readonly onSearchChange: (value: string) => void;
  readonly onStatusFilterChange: (next: AppRequestStatusFilter) => void;
  readonly onIssueTypeFilterChange: (next: string) => void;
  readonly onSort: (field: string, direction: 'asc' | 'desc') => void;
  readonly onOffset: (offset: number) => void;
  readonly onDismissError: () => void;
  readonly onDismissSaved: () => void;
  readonly onCancelReject: () => void;
  readonly onCancelApproveProject: () => void;
  readonly onConfirmApproveProject: (() => void) | undefined;

  /** `undefined` ⇒ the control is not rendered for this user. */
  readonly onApprove: ((request: AppRequestRow) => void) | undefined;
  readonly onOpenReject: ((request: AppRequestRow) => void) | undefined;
  readonly onConfirmReject: ((comment: string) => void) | undefined;
}

/**
 * The two `data`-derived fields, defaulted in one place — the same extraction
 * `useAdminProjectsPage.readListing` makes, and for the same reason: an
 * unresolved query defaulting to "empty page, zero total" is a fact about the
 * RESPONSE, not about the hook.
 */
function readListing(data: AppRequestsPage | undefined): {
  rows: readonly AppRequestRow[];
  total: number;
} {
  return { rows: data?.rows ?? [], total: data?.total ?? 0 };
}

export function useAdminAppRequestsPage(): AdminAppRequestsPageState {
  const [search, setSearch] = useState('');
  const [statusFilter, setStatusFilter] = useState<AppRequestStatusFilter>('pending');
  const [issueTypeFilter, setIssueTypeFilter] = useState<string>(readIssueTypeFromLocation);
  const [offset, setOffset] = useState(0);
  const [sortField, setSortField] = useState('created_at');
  const [sortDirection, setSortDirection] = useState<'asc' | 'desc'>('desc');
  const [errorMessage, setErrorMessage] = useState('');
  const [savedMessage, setSavedMessage] = useState('');
  const [rejecting, setRejecting] = useState<AppRequestRow | null>(null);
  const [approvingProject, setApprovingProject] = useState<AppRequestRow | null>(null);

  // At the `read` level of the item the decisions are disabled, not hidden,
  // and go through the read-only guard (R3.4b, issue 2613).
  const access = useAdminWritable(ADMIN_ITEM.appRequests);

  const listQuery = useAdminAppRequests({
    limit: ADMIN_APP_REQUESTS_PAGE_SIZE,
    offset,
    search: search || undefined,
    // `all` is the absence of the filter, not a fourth value the server knows.
    status: statusFilter === 'all' ? undefined : statusFilter,
    issueType: issueTypeFilter || undefined,
    sortBy: sortField,
    sortOrder: sortDirection,
  });

  /**
   * The issue-type filter's OPTION list, not its data — deliberately
   * unfiltered by `issueType` (and by `search`/`status`) so picking a type
   * never shrinks the set of types offered. See this module's header.
   */
  const issueTypeOptionsQuery = useAdminAppRequests({
    limit: ISSUE_TYPE_SAMPLE_SIZE,
    offset: 0,
    sortBy: 'created_at',
    sortOrder: 'desc',
  });

  const decide = access.guard(useDecideAppRequest());

  const listing = useMemo(() => readListing(listQuery.data), [listQuery.data]);
  useClampOffset(
    listQuery.data !== undefined,
    { offset, pageSize: ADMIN_APP_REQUESTS_PAGE_SIZE, shown: listing.rows.length, total: listing.total },
    setOffset,
  );

  const issueTypeOptions = useMemo(() => {
    const labels = new Set<string>();
    for (const row of issueTypeOptionsQuery.data?.rows ?? []) {
      const label = row.issue_type.trim();
      if (label) labels.add(label);
    }
    // The active filter stays selectable even when the sample above did not
    // happen to contain it (a deep link, or a label that aged out of the
    // most recent 100 rows).
    if (issueTypeFilter) labels.add(issueTypeFilter);
    return Array.from(labels).sort((a, b) => a.localeCompare(b));
  }, [issueTypeOptionsQuery.data, issueTypeFilter]);

  /**
   * Rows with a decision in flight. Read from react-query's `variables` (the
   * in-flight input) rather than tracked separately, so it cannot drift.
   */
  const pendingIds = useMemo(() => {
    const inFlight = new Set<string>();
    if (decide.isPending && decide.variables) inFlight.add(decide.variables.id);
    return inFlight;
  }, [decide.isPending, decide.variables]);

  /**
   * A refused decision must SAY so, in the server's own words where it gave
   * them. The reference page swallows every failure into an empty `catch` with
   * the comment "Error handled by RTK Query" — which handles nothing — so a 403
   * there reads as a row that simply did not change.
   */
  const runDecision = useCallback(
    (decision: { id: string; status: 'approved' | 'rejected'; rejection_comment?: string }) => {
      setErrorMessage('');
      setSavedMessage('');
      decide.mutate(decision, {
        onSuccess: () => setSavedMessage(decision.status),
        onError: (error) =>
          setErrorMessage(
            failureReason(error) ?? t('pages.admin.appRequests.error.decide', 'Failed to record the decision.'),
          ),
      });
    },
    [decide],
  );

  // A Project Request creates a project when it is approved, so it asks first;
  // every other request only records the answer and tells the requester.
  const onApprove = useCallback(
    (request: AppRequestRow) => {
      if (request.issue_type === PROJECT_REQUEST_ISSUE_TYPE) {
        setApprovingProject(request);
        return;
      }
      runDecision({ id: request.id, status: 'approved' });
    },
    [runDecision],
  );

  const onConfirmApproveProject = useCallback(() => {
    if (approvingProject === null) return;
    runDecision({ id: approvingProject.id, status: 'approved' });
    setApprovingProject(null);
  }, [approvingProject, runDecision]);

  /**
   * The dialog collects the reason and this closes it. The reason is REQUIRED —
   * the server refuses a rejection without one, so a dialog that let an empty
   * comment through would be sending a request it knows will fail.
   */
  const onConfirmReject = useCallback(
    (comment: string) => {
      const trimmed = comment.trim();
      if (rejecting === null || trimmed === '') return;
      runDecision({ id: rejecting.id, status: 'rejected', rejection_comment: trimmed });
      setRejecting(null);
    },
    [rejecting, runDecision],
  );

  const onSearchChange = useCallback((value: string) => {
    setSearch(value);
    setOffset(0);
  }, []);

  const onStatusFilterChange = useCallback((next: AppRequestStatusFilter) => {
    setStatusFilter(next);
    setOffset(0);
  }, []);

  const onIssueTypeFilterChange = useCallback((next: string) => {
    setIssueTypeFilter(next);
    writeIssueTypeToLocation(next);
    setOffset(0);
  }, []);

  const onSort = useCallback((field: string, direction: 'asc' | 'desc') => {
    setSortField(field);
    setSortDirection(direction);
    setOffset(0);
  }, []);

  return {
    search,
    statusFilter,
    offset,
    sortField,
    sortDirection,

    issueTypeFilter,
    issueTypeOptions,

    rows: listing.rows,
    total: listing.total,
    isFetching: listQuery.isFetching,
    isError: listQuery.isError,
    onRetry: () => void listQuery.refetch(),
    unavailableReason: failureReason(listQuery.error),
    pendingIds,
    errorMessage,
    savedMessage,
    // A level that drops to read under an open reject dialog closes it
    // (R3.4b): the dialog is a write, and its confirm would send nothing.
    rejecting: access.writable ? rejecting : null,
    approvingProject: access.writable ? approvingProject : null,

    onSearchChange,
    onStatusFilterChange,
    onIssueTypeFilterChange,
    onSort,
    onOffset: setOffset,
    onDismissError: useCallback(() => setErrorMessage(''), []),
    onDismissSaved: useCallback(() => setSavedMessage(''), []),
    onCancelReject: useCallback(() => setRejecting(null), []),
    onCancelApproveProject: useCallback(() => setApprovingProject(null), []),
    onConfirmApproveProject,

    onApprove,
    onOpenReject: setRejecting,
    onConfirmReject,
  };
}
