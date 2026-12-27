/**
 * State, data and write handlers for `pages/admin/Projects.tsx` (unit A14).
 *
 * Split out of the page for the same reason `useAdminUsersPage` is: the page
 * component stays a render, and the branching that decides WHICH controls exist
 * lives in one place instead of being spread across near-identical ternaries in
 * JSX.
 *
 * The `undefined`-means-absent convention is the same one the Users port
 * established: `AdminProjectsTable` renders no control at all for a handler it
 * was not given, so "this deployment cannot do that" and "this user may not"
 * collapse into one representation and cannot disagree with each other.
 */
import { useCallback, useMemo, useState } from 'react';

import { t } from '@/shared/i18n';

import { useAdminDeepLink } from './adminDeepLink';
import { useClampOffset } from './useAdminListUrlState';
import { ADMIN_ACTION, ADMIN_ITEM } from './adminItemIds';
import { useAdminConsole } from './api/adminConsoleApi';
import { useAdminWritable } from './adminWriteAccess';
import { downloadCsv, fetchAllPages } from './adminCsv';
import { buildAdminProjectsCsv } from './adminProjectsCsv';
import {
  fetchAdminProjectsPage,
  useAdminProjects,
  useSuspendAdminProject,
  type AdminProjectRow,
  type AdminProjectsPage,
  type ProjectType,
} from './api/adminProjectsApi';
import { useAdminProjectProvisioning, type AdminProjectProvisioningState } from './useAdminProjectProvisioning';

/** Tab index → the `project_type` the server filters on. */
const PROJECT_TYPES: readonly ProjectType[] = ['team', 'personal'];
export const ADMIN_PROJECTS_PAGE_SIZE = 20;

export interface AdminProjectsPageState {
  readonly activeTab: number;
  readonly projectType: ProjectType;
  readonly search: string;
  readonly offset: number;
  readonly sortField: string;
  readonly sortDirection: 'asc' | 'desc';
  readonly errorMessage: string;

  readonly rows: readonly AdminProjectRow[];
  readonly total: number;
  readonly counts: { readonly team: number; readonly personal: number };
  readonly isFetching: boolean;
  readonly isError: boolean;
  /** Asks for the list again after a failure. */
  readonly onRetry: () => void;
  readonly isExporting: boolean;
  readonly pendingIds: ReadonlySet<string>;

  /** The project whose member dialog is open, or `null`. */
  readonly memberProject: AdminProjectRow | null;
  /** The project whose activity drawer is open, or `null`. */
  readonly activityProject: AdminProjectRow | null;
  /** The project whose Send to cloud dialog is open, or `null`. */
  readonly cloudExecutorProject: AdminProjectRow | null;
  /** Presentation only: whether the operator's config advertises the project write. */
  readonly canEditProjects: boolean;

  readonly onTabChange: (event: unknown, next: number) => void;
  readonly onSearchChange: (value: string) => void;
  readonly onSort: (field: string, direction: 'asc' | 'desc') => void;
  readonly onOffset: (offset: number) => void;
  readonly onDismissError: () => void;
  readonly onOpenActivity: (project: AdminProjectRow) => void;
  readonly onCloseActivity: () => void;
  readonly onCloseMembers: () => void;
  /** Always present: the dialog reads; `canEditProjects` decides whether it writes. */
  readonly onOpenCloudExecutor: (project: AdminProjectRow) => void;
  readonly onCloseCloudExecutor: () => void;
  /** Downloads every row the current tab + search select, as CSV. */
  readonly onExport: () => void;

  /** `undefined` ⇒ the control is not rendered for this user. */
  readonly onToggleSuspended: ((project: AdminProjectRow) => void) | undefined;
  readonly onOpenMembers: ((project: AdminProjectRow) => void) | undefined;

  /** Create, delete and the row selection that arms the delete. */
  readonly provisioning: AdminProjectProvisioningState;
}

/**
 * The three `data`-derived fields, defaulted in one place. Extracted for the
 * same reason `useAdminUsersPage.readListing` is: the `?.`/`??` links inline
 * push the hook past the repo's complexity budget, and an un-resolved query
 * defaulting to "empty page, zero counts" is a fact about the RESPONSE, not
 * about the hook.
 */
function readListing(data: AdminProjectsPage | undefined): {
  rows: readonly AdminProjectRow[];
  total: number;
  counts: { readonly team: number; readonly personal: number };
} {
  return {
    rows: data?.rows ?? [],
    total: data?.total ?? 0,
    counts: data?.counts ?? { team: 0, personal: 0 },
  };
}

export function useAdminProjectsPage(): AdminProjectsPageState {
  const [activeTab, setActiveTab] = useState(0);
  const [search, setSearch] = useState('');
  const [offset, setOffset] = useState(0);
  const [sortField, setSortField] = useState('name');
  const [sortDirection, setSortDirection] = useState<'asc' | 'desc'>('asc');
  const [errorMessage, setErrorMessage] = useState('');
  const [memberProject, setMemberProject] = useState<AdminProjectRow | null>(null);
  const [activityProject, setActivityProject] = useState<AdminProjectRow | null>(null);
  const [cloudExecutorProject, setCloudExecutorProject] = useState<AdminProjectRow | null>(null);
  const [isExporting, setIsExporting] = useState(false);

  const projectType = PROJECT_TYPES[activeTab] ?? 'team';
  // At the `read` level of the projects item the writes are disabled, not
  // hidden, and go through the read-only guard (R3.4b, issue 2613).
  const access = useAdminWritable(ADMIN_ITEM.projects);
  const editsProjects = useAdminConsole().holdsAction(ADMIN_ACTION.projectsEdit) === true;

  const listQuery = useAdminProjects({
    limit: ADMIN_PROJECTS_PAGE_SIZE,
    offset,
    search: search || undefined,
    projectType,
    sortBy: sortField,
    sortOrder: sortDirection,
  });

  const suspendProject = access.guard(useSuspendAdminProject());

  const listing = useMemo(() => readListing(listQuery.data), [listQuery.data]);
  useClampOffset(
    listQuery.data !== undefined,
    { offset, pageSize: ADMIN_PROJECTS_PAGE_SIZE, shown: listing.rows.length, total: listing.total },
    setOffset,
  );

  const provisioning = useAdminProjectProvisioning(listing.rows);
  const { clearSelection } = provisioning;

  /**
   * Rows with a mutation in flight. Read from react-query's `variables` (the
   * in-flight input) rather than tracked separately, so it cannot drift.
   */
  const pendingIds = useMemo(() => {
    const pending = new Set<string>();
    if (suspendProject.isPending && suspendProject.variables) {
      pending.add(suspendProject.variables.projectId);
    }
    return pending;
  }, [suspendProject.isPending, suspendProject.variables]);

  /*
   * Every control below that changes WHICH rows are listed also drops the
   * selection. Keeping it would arm the delete dialog with ids whose rows are no
   * longer on screen — see `./useAdminProjectProvisioning`. Sorting is included:
   * it is SERVER-side and resets to page 0, so it replaces which twenty rows are
   * listed rather than merely reordering the ones on screen.
   */
  const onTabChange = useCallback(
    (_event: unknown, next: number) => {
      setActiveTab(next);
      setOffset(0);
      setSearch('');
      setErrorMessage('');
      clearSelection();
    },
    [clearSelection],
  );

  const onSearchChange = useCallback(
    (value: string) => {
      setSearch(value);
      setOffset(0);
      clearSelection();
    },
    [clearSelection],
  );

  // A hit of the command palette opens the list already searched (issue 4202).
  useAdminDeepLink(({ q }) => {
    if (q !== '') onSearchChange(q);
  });

  const onSort = useCallback(
    (field: string, direction: 'asc' | 'desc') => {
      setSortField(field);
      setSortDirection(direction);
      setOffset(0);
      clearSelection();
    },
    [clearSelection],
  );

  /**
   * A rejected write must SAY so. The reference page swallows every failure
   * ("Error handling via RTK Query cache invalidation", which does nothing of
   * the kind), so a 403 there reads as "nothing happened" — and suspension is
   * a control whose whole feedback is a row going grey.
   */
  const handleToggleSuspended = useCallback(
    (project: AdminProjectRow) => {
      setErrorMessage('');
      suspendProject.mutate(
        { projectId: project.id, suspended: !project.suspended },
        {
          onError: (error) =>
            setErrorMessage(
              error instanceof Error && error.message
                ? error.message
                : t('pages.admin.projects.error.suspend', 'Failed to change the suspended state.'),
            ),
        },
      );
    },
    [suspendProject],
  );

  /**
   * Export. CSV rather than the reference's .xlsx — see `./adminCsv` for why
   * the format differs. A failure is REPORTED through the same Alert the
   * suspend path uses: the reference catches and discards it, so a 403 there
   * looks like a click that did nothing.
   */
  const onExport = useCallback(() => {
    setErrorMessage('');
    setIsExporting(true);
    void (async () => {
      try {
        const { rows, truncated } = await fetchAllPages((limit, offset) =>
          fetchAdminProjectsPage({
            limit,
            offset,
            search: search || undefined,
            projectType,
            sortBy: sortField,
            sortOrder: sortDirection,
          }),
        );
        downloadCsv(`projects-${projectType}.csv`, buildAdminProjectsCsv(rows));
        // A capped walk still downloads — but silently, a short file is
        // indistinguishable from a complete one, so it has to SAY so.
        if (truncated) {
          setErrorMessage(
            // `rows`, not `count`: i18next reads `count` as a plural selector
            // and would look for `_one`/`_other` keys this bundle has not got.
            t(
              'pages.admin.projects.export.truncated',
              'The export was capped: the file holds the first {{rows}} projects, not the whole list.',
              { rows: rows.length },
            ),
          );
        }
      } catch (error) {
        setErrorMessage(
          error instanceof Error && error.message
            ? error.message
            : t('pages.admin.projects.error.export', 'Failed to export the project list.'),
        );
      } finally {
        setIsExporting(false);
      }
    })();
  }, [search, projectType, sortField, sortDirection]);

  return {
    activeTab,
    projectType,
    search,
    offset,
    sortField,
    sortDirection,
    errorMessage,

    rows: listing.rows,
    total: listing.total,
    counts: listing.counts,
    isFetching: listQuery.isFetching,
    isError: listQuery.isError,
    onRetry: () => void listQuery.refetch(),
    isExporting,
    pendingIds,

    memberProject,
    activityProject,
    cloudExecutorProject,
    canEditProjects: access.writable && editsProjects,

    onTabChange,
    onSearchChange,
    onSort,
    onOffset: useCallback(
      (next: number) => {
        setOffset(next);
        clearSelection();
      },
      [clearSelection],
    ),
    onDismissError: useCallback(() => setErrorMessage(''), []),
    onOpenActivity: useCallback((project: AdminProjectRow) => setActivityProject(project), []),
    onCloseActivity: useCallback(() => setActivityProject(null), []),
    onCloseMembers: useCallback(() => setMemberProject(null), []),
    onOpenCloudExecutor: setCloudExecutorProject,
    onCloseCloudExecutor: useCallback(() => setCloudExecutorProject(null), []),
    onExport,

    onToggleSuspended: handleToggleSuspended,
    onOpenMembers: setMemberProject,

    provisioning,
  };
}
