import { type ReactNode, useCallback, useEffect, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import type { SxProps, Theme } from '@mui/material/styles';

import { useNavigate } from '@tanstack/react-router';

import { useEntityPins } from '@/entities/entity-folder';
import { isMcpToolkit } from '@/entities/toolkit';
import { isPublicProject } from '@/entities/project';
import { ToolkitsList, type ToolkitListItem } from '@/features/toolkits';
import type { ToolkitInstance } from '@/shared/api/generated/model';
import { getConfig } from '@/shared/config';
import { useDebounce } from '@/shared/lib/useDebounce';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { t } from '@/shared/i18n';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';
import { EntityCard, EntitySelectionProvider, entityTypeIcon } from '@/shared/ui/EntityCardList';
import { NoticeToast } from '@/shared/ui/NoticeToast';
import { EntityFolderDnd, EntityFolderScope, useFolderFilter } from '@/widgets/entity-folders';
import { pageBodySx, pageSx, useListSearchQuery } from '@/widgets/page-header';
import { usePermissionSet } from '@/widgets/sidebar';

import { useDeletedNotice } from './lib/toolkitDeletedNotice';
import { pinnedFirst, toListItem, toolkitTypeLabel, toTypeTagList } from './lib/toolkitListRows';
import { useFolderRows } from './lib/useFolderRows';
import { MAX_QUERY_LENGTH, MAX_TYPE_FILTERS, usePagedToolkitRows } from './lib/usePagedToolkitRows';
import { useToolkitSelection } from './lib/useToolkitSelection';
import { toolkitsCopy } from './lib/toolkitsCopy';
import { useSelectedProjectId } from './lib/useSelectedProjectId';
import { EmptyFolderNote } from './ui/EmptyFolderNote';
import { ToolkitsSidebar } from './ui/ToolkitsSidebar';

/** How long the search text must rest before the list asks the server for it. */
const SEARCH_DEBOUNCE_MS = 300;

const listSx: SxProps<Theme> = { height: '100%' };

export interface ToolkitsProps {
  readonly isMCP?: boolean;
}

/** Same `entities/project`'s `isPublicProject` + `shared/config`'s `getConfig()` two-line reproduction `pages/agents/lib/isPublicAgentsProject.ts`'s own doc comment already establishes for that page's identical need — `pages/toolkits`'s own copy, not a new concept. */
function isPublicToolkitsProject(projectId: string | undefined): boolean {
  if (projectId === undefined) return false;
  const config = getConfig();
  if (config.status !== 'ok') return false;
  return isPublicProject(projectId, config.config.vite_public_project_id);
}

/** Baseline navigate-to-create-page condition (`ToolkitsList.jsx:97-131`) — mirrored, not imported (`features/toolkits`' public `index.ts` doesn't export its own same-named copy either). Exported so this page's own test file can exercise the gate directly, no network mock needed. */
export function shouldRedirectToCreatePage(input: {
  readonly isPublicProject: boolean;
  readonly isLoading: boolean;
  readonly isError: boolean;
  readonly hasMoreRawPages: boolean;
  readonly scopedItemCount: number;
  readonly selectedTypesCount: number;
  /** A search is on: an empty answer to it is "nothing matches", not an empty project (issue 2910). */
  readonly searching?: boolean;
}): boolean {
  const { isPublicProject: isPublic, isLoading, isError, hasMoreRawPages, scopedItemCount, selectedTypesCount, searching = false } = input;
  return !isPublic && !isLoading && !isError && !hasMoreRawPages && scopedItemCount === 0 && selectedTypesCount === 0 && !searching;
}

interface UseToolkitsListDataResult {
  readonly data: readonly ToolkitListItem[];
  /** The rows of this list's kind loaded so far, before the type filter and the search. */
  readonly scopedCount: number;
  readonly tagList: readonly { readonly id: number; readonly name: string; readonly label?: string }[];
  readonly selectedTypes: readonly string[];
  readonly onSelectType: (typeName: string) => void;
  readonly onClearTypes: () => void;
  readonly onLoadMore: () => void;
  readonly isLoading: boolean;
  readonly isFetchingMore: boolean;
  /** A new search or filter is loading; the previous results are still listed. */
  readonly isRefreshing: boolean;
  readonly isError: boolean;
  readonly hasMore: boolean;
  readonly totalCount: number;
  readonly isRedirectEligible: boolean;
}

/**
 * Every toolkit type seen in this project and list so far. The "Types" filter lists these, and a filtered page holds
 * only the selected types, so deriving the list from the rows on screen would shrink it to the selection and leave no
 * other type to pick. Starts over with the project or the list's kind.
 */
function useKnownTypes(scopeKey: string, rows: readonly ToolkitInstance[]): readonly string[] {
  const [known, setKnown] = useState<{ readonly scopeKey: string; readonly types: readonly string[] }>({ scopeKey, types: [] });
  const current = known.scopeKey === scopeKey ? known.types : [];
  const fresh = [...new Set(rows.map((row) => row.type))].filter((type) => !current.includes(type));
  if (known.scopeKey !== scopeKey || fresh.length > 0) {
    const types = [...current, ...fresh];
    setKnown({ scopeKey, types });
    return types;
  }
  return current;
}

/**
 * MCP-scoping, the server-side search and type filter, and the redirect gate, layered over {@link usePagedToolkitRows}
 * — split out of the `Toolkits` component body to keep its own cyclomatic complexity under the §3.5 budget.
 *
 * The search and the selected types go to the list endpoint (`query`, `type`), so they narrow the whole project and
 * the totals are the filtered ones, not just the pages loaded so far (issue 2910). The search is debounced.
 */
function useToolkitsListData(projectId: string | undefined, isMCP: boolean, isPublicProjectFlag: boolean, query: string): UseToolkitsListDataResult {
  const [selectedTypes, setSelectedTypes] = useState<readonly string[]>([]);
  const settledQuery = useDebounce(query.trim().slice(0, MAX_QUERY_LENGTH), SEARCH_DEBOUNCE_MS);
  const types = useMemo(() => [...selectedTypes].sort().slice(0, MAX_TYPE_FILTERS), [selectedTypes]);
  const filter = useMemo(() => ({ query: settledQuery, types }), [settledQuery, types]);
  const paged = usePagedToolkitRows(projectId, isMCP, filter);

  const scopedRows = useMemo(() => paged.rows.filter((row) => isMcpToolkit(row) === isMCP), [paged.rows, isMCP]);
  // The public project's lists have no pins (no folders either).
  const pinnedIds = useEntityPins(isPublicProjectFlag ? undefined : projectId, isMCP ? 'mcp' : 'toolkit').data;
  const data = useMemo(() => pinnedFirst(scopedRows.map(toListItem), pinnedIds), [scopedRows, pinnedIds]);
  const knownTypes = useKnownTypes(`${projectId ?? ''}|${String(isMCP)}`, scopedRows);
  const tagList = useMemo(() => toTypeTagList(knownTypes), [knownTypes]);

  const onSelectType = useCallback((typeName: string) => {
    setSelectedTypes((prev) => (prev.includes(typeName) ? prev.filter((type) => type !== typeName) : [...prev, typeName]));
  }, []);
  const onClearTypes = useCallback(() => setSelectedTypes([]), []);

  const isRedirectEligible = shouldRedirectToCreatePage({
    isPublicProject: isPublicProjectFlag,
    isLoading: paged.isLoading,
    isError: paged.isError,
    hasMoreRawPages: paged.hasMoreRawPages,
    scopedItemCount: scopedRows.length,
    selectedTypesCount: selectedTypes.length,
    searching: settledQuery !== '' || query.trim() !== '',
  });

  return {
    data,
    scopedCount: scopedRows.length,
    tagList,
    selectedTypes,
    onSelectType,
    onClearTypes,
    onLoadMore: paged.onLoadMore,
    isLoading: paged.isLoading,
    isFetchingMore: paged.isFetchingMore,
    isRefreshing: paged.isRefreshing,
    isError: paged.isError,
    hasMore: paged.hasMore,
    totalCount: paged.totalCount,
    isRedirectEligible,
  };
}

interface ToolkitCardProps {
  readonly item: ToolkitListItem;
  readonly isMCP: boolean;
  readonly onOpen: () => void;
}

/** One toolkit/MCP card: the shared `EntityCard`, with the toolkit's `type` in the chip slot (and the table's "Type" column). */
function ToolkitCard({ item, isMCP, onOpen }: ToolkitCardProps): ReactNode {
  return (
    <EntityCard
      data-testid="toolkit-card"
      item={{
        id: item.id,
        name: item.name,
        icon: entityTypeIcon(isMCP ? 'mcp' : 'toolkit'),
        tags: [{ id: item.type, name: toolkitTypeLabel(item.type) }],
        typeLabel: toolkitTypeLabel(item.type),
        onClick: onOpen,
      }}
    />
  );
}

/**
 * `/toolkits/:tab` and `/mcps/:tab` (ROUTE-030 family), ported from
 * `apps/elitea-ui/src/pages/Toolkits/Toolkits.jsx`; `isMCP` picks the surface.
 *
 * The list (ADR-0051 M1) has no toolbar row: search, New, the types filter,
 * the author card and the folders are in the right sidebar's List tab, and a
 * summary bar above the list keeps the search and the active types on screen
 * while that sidebar is closed. Rows are selectable, for Delete.
 *
 * This page talks to `useListToolkitInstances` directly: `no-deep-slice-import`
 * keeps `features/toolkits`' loader out of reach. The search (`query`, debounced)
 * and the types filter (`type`) go to the endpoint, so they narrow the whole
 * project and paging runs over the matches. `tagList` is the raw `type` strings
 * seen so far, not the baseline's per-type schema-derived label (see
 * `toTypeTagList`).
 */
export function Toolkits({ isMCP = false }: ToolkitsProps): ReactNode {
  const copy = toolkitsCopy(isMCP);

  const navigate = useNavigate();
  const projectId = useSelectedProjectId();
  const isPublic = isPublicToolkitsProject(projectId);
  const permissions = usePermissionSet(projectId);
  const canCreate = permissions.has(PERMISSIONS.toolkits.create) && !isPublic;
  const canDelete = permissions.has(PERMISSIONS.toolkits.delete) && permissions.has(PERMISSIONS.applications.delete);
  const kind = isMCP ? 'mcp' : 'toolkit';
  const folderFilter = useFolderFilter(isPublic ? undefined : projectId, kind);
  const query = useListSearchQuery();

  const list = useToolkitsListData(projectId, isMCP, isPublic, query);
  const rows = useFolderRows(list.data, folderFilter, list);

  const handleOpen = useCallback(
    (toolkitId: string) => {
      if (isMCP) {
        void navigate({ to: '/mcps/$tab/$mcpId', params: { tab: 'all', mcpId: toolkitId } });
      } else {
        void navigate({ to: '/toolkits/$tab/$toolkitId', params: { tab: 'all', toolkitId } });
      }
    },
    [isMCP, navigate],
  );

  const handleCreateClick = useCallback(() => {
    void navigate({ to: isMCP ? '/mcps/create' : '/toolkits/create' });
  }, [isMCP, navigate]);

  useEffect(() => {
    if (!list.isRedirectEligible) return;
    void navigate({ to: isMCP ? '/mcps/create' : '/toolkits/create', replace: true });
  }, [list.isRedirectEligible, isMCP, navigate]);

  const createAction = canCreate ? { label: copy.createLabel, testId: copy.createTestId, onClick: handleCreateClick } : undefined;

  const selection = useToolkitSelection(projectId, rows);
  const { selected } = selection;
  const deletedNotice = useDeletedNotice();

  return (
    <EntityFolderDnd
      projectId={isPublic ? undefined : projectId}
      kind={kind}
      permissions={permissions}
      selectedIds={selected.ids}
    >
    <Box sx={pageSx}>
      <ToolkitsSidebar
        isMCP={isMCP}
        projectId={projectId}
        isPublic={isPublic}
        canDelete={canDelete}
        permissions={permissions}
        createAction={createAction}
        selection={selection}
        types={{ tagList: list.tagList, selected: list.selectedTypes, onSelect: list.onSelectType, onClear: list.onClearTypes, isLoading: list.isLoading }}
      />
      <Box sx={pageBodySx}>
        <Box data-testid={copy.listTestId} aria-busy={list.isRefreshing}>
          {list.isRefreshing ? <LinearProgress data-testid="toolkits-refreshing" sx={{ height: 2 }} /> : null}
          <EntitySelectionProvider value={selected.selection}>
            <EntityFolderScope
            projectId={isPublic ? undefined : projectId}
            kind={kind}
            permissions={permissions}
          >
            <ToolkitsList
              sx={listSx}
              data={rows}
              renderCard={(item) => (
                <ToolkitCard
                  key={item.id}
                  item={item}
                  isMCP={isMCP}
                  onOpen={() => handleOpen(item.id)}
                />
              )}
              listState={{
                isLoading: list.isLoading,
                isFetchingMore: list.isFetchingMore,
                isError: list.isError,
                hasMore: list.hasMore,
                onLoadMore: list.onLoadMore,
                totalCount: folderFilter.active ? rows.length : list.totalCount,
              }}
              query={query}
              isMCP={isMCP}
              {...(folderFilter.active
                ? { emptyListPlaceHolder: <EmptyFolderNote /> }
                : { emptyStateConfig: { title: copy.emptyTitle, description: copy.emptyDescription, onCreateClick: handleCreateClick } })}
            />
          </EntityFolderScope>
          </EntitySelectionProvider>
        </Box>
      </Box>
      <DeleteEntityModal
        open={selection.confirmingDelete}
        name={t('pages.toolkits.toolkits.deleteSelection', '{{count}} selected', { count: selected.ids.length })}
        confirming={selection.deleting}
        onClose={() => selection.setConfirmingDelete(false)}
        onConfirm={() => void selection.deleteSelected()}
      />
      <NoticeToast
        message={deletedNotice.message}
        onClose={deletedNotice.onClose}
        testId="toolkit-deleted-notice"
      />
    </Box>
    </EntityFolderDnd>
  );
}
