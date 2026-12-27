import { useCallback, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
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
    error,
    emptyMessage,
    isRowMuted,
    'data-testid': testId,
    getRowTestId,
    getRowData,
  } = props;
  const [ref, width] = useContainerWidth();
  const { visibleColumns, gridTemplateColumns } = useResponsiveColumns({
    columns,
    containerWidth: width,
    showCheckbox: selection !== undefined,
  });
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
  const rowData = (row: Row): Readonly<Record<`data-${string}`, string | undefined>> => ({
    ...getRowData?.(row),
    ...(isRowMuted?.(row) === true ? { 'data-muted': 'true' } : {}),
  });

  return (
    <Box ref={ref} aria-busy={isLoading} sx={frameSx}>
      {error !== undefined ? (
        <Box role="alert" data-testid={testId === undefined ? undefined : `${testId}-error`} sx={errorSx}>
          <Typography variant="bodyMedium">{error.message}</Typography>
          <Button size="small" onClick={error.onRetry}>
            {t('shared.ui.gridTable.retry', 'Try again')}
          </Button>
        </Box>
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
          <GridTableBody>
            {rows.map((row) => {
              const key = getRowKey(row);
              const canSelect = selection?.isSelectable?.(row) ?? true;
              return (
                <GridTableRow
                  key={key}
                  row={row}
                  rowKey={key}
                  columns={visibleColumns}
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

const frameSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  flex: 1,
  minHeight: 0,
  minWidth: 0,
  width: '100%',
  '& tr[data-muted="true"] > td': { opacity: 0.55 },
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
