import { useCallback, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { GridTable, GridTableBody } from './GridTable';
import { GridTableHeader } from './GridTableHeader';
import { GridTableRow } from './GridTableRow';
import type { GridTableColumn, GridTableSort } from './model';
import { useResponsiveColumns } from './useResponsiveColumns';

/** The table's checkboxes. The page owns the selected keys (they may outlive a page of rows). */
export interface DataTableSelection<Row> {
  readonly selectedKeys: readonly string[];
  readonly onChange: (keys: string[]) => void;
  /** A row that may not be chosen (a view-only caller, a row being saved) shows no active box. */
  readonly isSelectable?: ((row: Row) => boolean) | undefined;
  /** "Select <name>": the checkbox of a row is named after the row. */
  readonly getLabel: (row: Row) => string;
  readonly selectAllLabel: string;
}

/** The load failed: the message and the way to ask again. */
export interface DataTableError {
  readonly message: string;
  readonly onRetry: () => void;
}

export interface DataTableProps<Row> {
  readonly columns: readonly GridTableColumn<Row>[];
  readonly rows: readonly Row[];
  readonly getRowKey: (row: Row) => string;
  /** The accessible name of the table. */
  readonly label: string;
  /** The sorted column. The sort is the page's: it sorts the rows, or sends the order to the server. */
  readonly sort?: GridTableSort | undefined;
  readonly onSort?: ((field: string) => void) | undefined;
  readonly selection?: DataTableSelection<Row> | undefined;
  /** Opens the row. The row is then focusable; its action buttons keep their own clicks. */
  readonly onRowClick?: ((row: Row) => void) | undefined;
  readonly isLoading?: boolean | undefined;
  /**
   * Rows are shown and a newer list is on its way (a page, a sort or a search
   * was asked for): the table is marked busy and a quiet line runs above it;
   * the rows stay.
   */
  readonly isFetching?: boolean | undefined;
  /**
   * The load failed. The table then shows the message and "Try again" and never
   * the empty text, so a page passes its error here and draws no alert of its own.
   */
  readonly error?: DataTableError | undefined;
  readonly emptyMessage?: ReactNode;
  /** A row drawn dimmed (a suspended person), still readable. */
  readonly isRowMuted?: ((row: Row) => boolean) | undefined;
  readonly 'data-testid'?: string | undefined;
  /** Further `data-*` attributes of a row, for a journey or a test to address it by. */
  readonly getRowData?: ((row: Row) => Readonly<Record<`data-${string}`, string | undefined>>) | undefined;
  /** The test id of a row. */
  readonly getRowTestId?: ((row: Row) => string) | undefined;
}

function FetchingBar({ active, testId }: { readonly active: boolean; readonly testId: string | undefined }): ReactNode {
  if (!active) return null;
  return (
    <LinearProgress aria-hidden data-testid={testId === undefined ? undefined : `${testId}-fetching`} sx={fetchingSx} />
  );
}

function LoadFailure({
  error,
  testId,
}: {
  readonly error: NonNullable<DataTableProps<unknown>['error']>;
  readonly testId: string | undefined;
}): ReactNode {
  return (
    <Box role="alert" data-testid={testId === undefined ? undefined : `${testId}-error`} sx={errorSx}>
      <Typography variant="bodyMedium">{error.message}</Typography>
      <Button size="small" onClick={error.onRetry}>
        {t('shared.ui.gridTable.retry', 'Try again')}
      </Button>
    </Box>
  );
}

function rowDataOf<Row>(
  getRowData: DataTableProps<Row>['getRowData'],
  isRowMuted: DataTableProps<Row>['isRowMuted'],
): (row: Row) => Readonly<Record<`data-${string}`, string | undefined>> {
  return (row) => ({
    ...getRowData?.(row),
    ...(isRowMuted?.(row) === true ? { 'data-muted': 'true' } : {}),
  });
}

function useRowSelection<Row>(
  rows: readonly Row[],
  getRowKey: (row: Row) => string,
  selection: DataTableProps<Row>['selection'],
) {
  const selected = useMemo(() => new Set(selection?.selectedKeys ?? []), [selection?.selectedKeys]);
  const selectable = useMemo(
    () => (selection === undefined ? [] : rows.filter((row) => selection.isSelectable?.(row) ?? true).map(getRowKey)),
    [rows, selection, getRowKey],
  );
  const chosen = selectable.filter((key) => selected.has(key)).length;
  const toggleAll = useCallback(() => {
    if (selection === undefined) return;
    const all = selectable.length > 0 && chosen === selectable.length;
    const page = new Set(selectable);
    selection.onChange(
      all
        ? selection.selectedKeys.filter((key) => !page.has(key))
        : [...new Set([...selection.selectedKeys, ...selectable])],
    );
  }, [selection, selectable, chosen]);
  const toggleRow = (key: string): void => {
    if (selection === undefined) return;
    selection.onChange(
      selected.has(key) ? selection.selectedKeys.filter((other) => other !== key) : [...selection.selectedKeys, key],
    );
  };
  return { selected, selectable, chosen, toggleAll, toggleRow };
}

/**
 * The table of the console (ADR-0062 decision 4) as one component: `GridTable`
 * with its header, rows and checkboxes, the narrow-window rule (columns hide by
 * their `hideBelow`, the page never scrolls sideways), and one loading, empty
 * and error state; the error offers "Try again". Sorting and paging stay the
 * page's, so a list that sorts on the server keeps doing so.
 */
export function DataTable<Row>(props: DataTableProps<Row>): ReactNode {
  const {
    columns,
    rows,
    getRowKey,
    label,
    sort,
    onSort,
    selection,
    onRowClick,
    isLoading = false,
    isFetching = false,
    error,
    emptyMessage,
    isRowMuted,
    'data-testid': testId,
    getRowTestId,
    getRowData,
  } = props;
  const [ref, width] = useContainerWidth();
  const { visibleColumns, detailColumns, gridTemplateColumns } = useResponsiveColumns({
    columns,
    containerWidth: width,
    showCheckbox: selection !== undefined,
  });
  const { selected, selectable, chosen, toggleAll, toggleRow } = useRowSelection(rows, getRowKey, selection);
  const rowData = rowDataOf(getRowData, isRowMuted);

  return (
    <Box ref={ref} aria-busy={isLoading || isFetching} sx={frameSx}>
      <FetchingBar active={isFetching && error === undefined && !isLoading} testId={testId} />
      {error !== undefined ? (
        <LoadFailure error={error} testId={testId} />
      ) : (
        <GridTable
          isLoading={isLoading}
          isEmpty={rows.length === 0}
          emptyMessage={emptyMessage}
          data-testid={testId}
          label={label}
        >
          <GridTableHeader
            columns={visibleColumns}
            gridTemplateColumns={gridTemplateColumns}
            sort={sort}
            onSort={onSort}
            selectAll={
              selection === undefined
                ? undefined
                : {
                    checked: selectable.length > 0 && chosen === selectable.length,
                    indeterminate: chosen > 0 && chosen < selectable.length,
                    onChange: toggleAll,
                    disabled: selectable.length === 0,
                    label: selection.selectAllLabel,
                  }
            }
            testIdPrefix={testId}
          />
          <GridTableBody label={label}>
            {rows.map((row) => {
              const key = getRowKey(row);
              const canSelect = selection?.isSelectable?.(row) ?? true;
              return (
                <GridTableRow
                  key={key}
                  row={row}
                  rowKey={key}
                  columns={visibleColumns}
                  detailColumns={detailColumns}
                  gridTemplateColumns={gridTemplateColumns}
                  cellTestIdPrefix={testId}
                  data-testid={getRowTestId?.(row)}
                  dataAttributes={rowData(row)}
                  onClick={onRowClick === undefined ? undefined : () => onRowClick(row)}
                  select={
                    selection === undefined
                      ? undefined
                      : {
                          checked: selected.has(key),
                          onChange: () => toggleRow(key),
                          disabled: !canSelect,
                          label: selection.getLabel(row),
                        }
                  }
                />
              );
            })}
          </GridTableBody>
        </GridTable>
      )}
    </Box>
  );
}

/** The width of the element in px, kept current; infinite where nothing can measure (every column shows). */
function useContainerWidth(): [React.RefObject<HTMLDivElement | null>, number] {
  const ref = useRef<HTMLDivElement | null>(null);
  const [width, setWidth] = useState(Number.POSITIVE_INFINITY);
  useLayoutEffect(() => {
    const element = ref.current;
    if (element === null || typeof ResizeObserver === 'undefined') return;
    setWidth(element.clientWidth || Number.POSITIVE_INFINITY);
    const observer = new ResizeObserver((entries) => {
      const next = entries[0]?.contentRect.width;
      if (next !== undefined && next > 0) setWidth(next);
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return [ref, width];
}

const MUTED_CELL = '& tr[data-muted="true"] > td';

/** In a muted row, beside a status: the topmost elements that hold none. Text there needs an element of its own. */
const MUTED_PARTS = [
  'td:has([data-tone]) > :not([data-tone], :has([data-tone]))',
  'td :has([data-tone]):not([data-tone]) > :not([data-tone], :has([data-tone]))',
]
  .map((part) => `& tr[data-muted="true"] > ${part}`)
  .join(', ');

const frameSx: SxProps<Theme> = {
  position: 'relative',
  display: 'flex',
  flexDirection: 'column',
  flex: 1,
  minHeight: 0,
  minWidth: 0,
  width: '100%',
  // A status keeps its full colour in a muted row: dimmed, its word falls under 4.5:1. Everything beside it is dimmed.
  // Three rules: an engine without `:has()` drops the last two and still dims the whole row.
  [MUTED_CELL]: { opacity: 0.55 },
  [`${MUTED_CELL}:has([data-tone])`]: { opacity: 1 },
  [MUTED_PARTS]: { opacity: 0.55 },
};

const fetchingSx: SxProps<Theme> = {
  position: 'absolute',
  top: 0,
  left: 0,
  right: 0,
  height: '0.125rem',
  opacity: 0.6,
};

const errorSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'center',
  justifyContent: 'center',
  gap: 1,
  padding: 6,
  color: 'role.text',
};
