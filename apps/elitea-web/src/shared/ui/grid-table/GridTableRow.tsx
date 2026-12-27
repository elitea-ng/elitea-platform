import type { KeyboardEvent, ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { TABLE_ROW_MIN_HEIGHT, TABLE_RULE_WIDTH } from './tableStyle';

import { BaseCheckbox } from '../BaseCheckbox';
import { TypographyWithConditionalTooltip } from '../TypographyWithConditionalTooltip';
import type { GridTableColumn, GridTableRowSelect } from './model';

// Set through spreads: the explicit table roles are deliberate, because `display: grid` on
// these elements drops their native roles in some browsers.
const ROW_ROLE = { role: 'row' } as const;
const CELL_ROLE = { role: 'cell' } as const;

export interface GridTableRowProps<Row> {
  readonly row: Row;
  readonly columns: readonly GridTableColumn<Row>[];
  /**
   * Columns that do not fit: their values read "label: value" under the first
   * cell, and a cell with a control in it keeps working there.
   */
  readonly detailColumns?: readonly GridTableColumn<Row>[] | undefined;
  /** The grid template the header uses too (`useResponsiveColumns`). */
  readonly gridTemplateColumns: string;
  /** The row's checkbox; absent means the table has no checkbox column. */
  readonly select?: GridTableRowSelect | undefined;
  /** Makes the whole row clickable (open the item); the row is then focusable and opens on Enter or Space. */
  readonly onClick?: (() => void) | undefined;
  /**
   * The row is the open one (a detail pane shows it), without a checkbox:
   * drawn as a selected row and announced with `aria-selected`.
   */
  readonly selected?: boolean | undefined;
  /** The row's identity, as `data-row-key`, for a test or a journey to address it by. */
  readonly rowKey?: string | undefined;
  /** Further `data-*` attributes on the row, for a test or a journey to address it by (#3894). */
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string | undefined>> | undefined;
  readonly 'data-testid'?: string | undefined;
  /** `<prefix>-column-value-<field>` on each cell. */
  readonly cellTestIdPrefix?: string | undefined;
}

/**
 * One row of a `GridTable`. Ported from
 * `apps/elitea-ui/src/[fsd]/entities/grid-table/ui/GridTableRow.jsx` and its
 * cells: a CSS grid row on the header's template, at least `2.5rem` high, a
 * `role.border` rule under it and `role.hover` under the pointer or when
 * selected. A cell is padded 8 / 16 px (scale steps 1 and 2) and holds its
 * column's `render`, or `row[field]` as one line of `bodyMedium` text with a
 * tooltip when it is cut.
 *
 * Deviations from the baseline: the hover is CSS, not a hovered-row state
 * kept by the page; the row's props are the row, its columns and its
 * checkbox — a cell's look comes from its column, not from per-row `sx`.
 */
export function GridTableRow<Row>({
  row,
  columns,
  detailColumns,
  gridTemplateColumns,
  select,
  onClick,
  selected,
  rowKey,
  dataAttributes,
  'data-testid': dataTestId,
  cellTestIdPrefix,
}: GridTableRowProps<Row>): ReactNode {
  const isSelected = selected ?? select?.checked;
  return (
    <Box
      component="tr"
      {...ROW_ROLE}
      data-testid={dataTestId}
      data-row-key={rowKey}
      {...dataAttributes}
      data-selected={isSelected === true ? 'true' : undefined}
      aria-selected={isSelected}
      tabIndex={onClick === undefined ? undefined : 0}
      sx={rowSx(gridTemplateColumns, onClick !== undefined)}
      onClick={onClick}
      onKeyDown={onClick === undefined ? undefined : (event: KeyboardEvent<HTMLElement>) => openOnKey(event, onClick)}
    >
      {select !== undefined && (
        <Box
          component="td"
          {...CELL_ROLE}
          sx={checkboxCellSx}
          onClick={(event) => {
            event.stopPropagation();
          }}
        >
          <BaseCheckbox
            size="small"
            checked={select.checked}
            aria-label={select.label}
            disabled={select.disabled}
            onChange={select.onChange}
          />
        </Box>
      )}
      {columns.map((column, index) => (
        <Box
          key={column.field}
          component="td"
          {...CELL_ROLE}
          data-testid={cellTestIdPrefix === undefined ? undefined : `${cellTestIdPrefix}-column-value-${column.field}`}
          sx={cellSx(column.align === 'right')}
        >
          {index === 0 && detailColumns !== undefined && detailColumns.length > 0 ? (
            <Box sx={stackSx}>
              <CellContent column={column} row={row} />
              <DetailLines columns={detailColumns} row={row} cellTestIdPrefix={cellTestIdPrefix} />
            </Box>
          ) : (
            <CellContent column={column} row={row} />
          )}
        </Box>
      ))}
    </Box>
  );
}

/** "label: value" for each column that does not fit; an empty value adds no line. */
function DetailLines<Row>({
  columns,
  row,
  cellTestIdPrefix,
}: {
  readonly columns: readonly GridTableColumn<Row>[];
  readonly row: Row;
  readonly cellTestIdPrefix: string | undefined;
}): ReactNode {
  return (
    <Box component="dl" sx={detailListSx}>
      {columns.map((column) => {
        const value =
          column.render === undefined ? fieldValue((row as Record<string, unknown>)[column.field]) : column.render(row);
        if (isEmptyValue(value)) return null;
        return (
          <Box
            key={column.field}
            sx={detailItemSx}
            data-testid={
              cellTestIdPrefix === undefined ? undefined : `${cellTestIdPrefix}-column-value-${column.field}`
            }
          >
            <Box component="dt" sx={detailLabelSx}>
              {column.label}:
            </Box>
            <Box component="dd" sx={detailValueSx}>
              {value}
            </Box>
          </Box>
        );
      })}
    </Box>
  );
}

/**
 * Enter or Space on the focused row itself opens it, as a click does. A key
 * pressed in a control inside the row (a button, a checkbox) is that
 * control's own.
 */
function openOnKey(event: KeyboardEvent<HTMLElement>, onClick: () => void): void {
  if (event.target !== event.currentTarget || (event.key !== 'Enter' && event.key !== ' ')) return;
  event.preventDefault();
  onClick();
}

function CellContent<Row>({ column, row }: { readonly column: GridTableColumn<Row>; readonly row: Row }): ReactNode {
  const alignEnd = column.align === 'right';
  const value =
    column.render === undefined ? fieldValue((row as Record<string, unknown>)[column.field]) : column.render(row);
  // An empty value shows "-" whether it came from the row or from `render`.
  const content = isEmptyValue(value) ? '-' : value;
  if (typeof content !== 'string') return content;
  return (
    <TypographyWithConditionalTooltip
      title={content}
      placement="top"
      variant="bodyMedium"
      sx={alignEnd ? cellTextEndSx : cellTextSx}
    >
      {content}
    </TypographyWithConditionalTooltip>
  );
}

/** `row[field]` as cell content: text or a number; anything else has no default look. */
function fieldValue(value: unknown): ReactNode {
  if (typeof value === 'number') return String(value);
  return typeof value === 'string' ? value : undefined;
}

/** The legacy `value ?? '-'`: nothing to show, or an empty string. */
function isEmptyValue(value: unknown): boolean {
  return value === null || value === undefined || value === false || value === '';
}

function rowSx(gridTemplateColumns: string, clickable: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    display: 'grid',
    gridTemplateColumns,
    alignItems: 'center',
    width: '100%',
    minHeight: TABLE_ROW_MIN_HEIGHT,
    flexShrink: 0,
    cursor: clickable ? 'pointer' : 'default',
    '&:focus-visible': { outline: `0.125rem solid ${theme.vars.palette.role.signal}`, outlineOffset: '-0.125rem' },
    borderBottom: `${TABLE_RULE_WIDTH} solid ${theme.vars.palette.role.border}`,
    transition: 'background-color 0.2s ease',
    '&:hover, &[data-selected="true"]': { backgroundColor: theme.vars.palette.role.hover },
    '&:first-of-type': {
      borderTopLeftRadius: theme.vars.shape.radiusMd,
      borderTopRightRadius: theme.vars.shape.radiusMd,
    },
    '&:last-of-type': {
      borderBottom: 'none',
      borderBottomLeftRadius: theme.vars.shape.radiusMd,
      borderBottomRightRadius: theme.vars.shape.radiusMd,
    },
  });
}

const checkboxCellSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', justifyContent: 'center', minWidth: 0 };

function cellSx(alignEnd: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    display: 'flex',
    alignItems: 'center',
    justifyContent: alignEnd ? 'flex-end' : 'flex-start',
    gap: 1,
    paddingY: 1,
    paddingX: 2,
    minWidth: 0,
    overflow: 'hidden',
    color: theme.vars.palette.role.text,
  });
}

// A cell's text takes two lines before it is cut: a name is not cut while there is room.
const clampSx = {
  display: '-webkit-box',
  WebkitBoxOrient: 'vertical',
  WebkitLineClamp: 2,
  whiteSpace: 'normal',
  overflowWrap: 'anywhere',
} as const;

const cellTextSx: SxProps<Theme> = { flex: 1, minWidth: 0, ...clampSx };

// Alignment belongs to the column: the text of a right-aligned column ends where its header ends.
const cellTextEndSx: SxProps<Theme> = { flex: 1, minWidth: 0, textAlign: 'right', ...clampSx };

const stackSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'flex-start',
  gap: 0.5,
  minWidth: 0,
  flex: 1,
};

const detailListSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  margin: 0,
  minWidth: 0,
  width: '100%',
};

const detailItemSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 1, minWidth: 0 };

const detailLabelSx: SxProps<Theme> = (theme: Theme) => ({
  ...theme.typography.labelMedium,
  color: theme.vars.palette.role.textMuted,
  margin: 0,
});

const detailValueSx: SxProps<Theme> = (theme: Theme) => ({
  ...theme.typography.bodySmall,
  color: theme.vars.palette.role.text,
  margin: 0,
  minWidth: 0,
  overflowWrap: 'anywhere',
});
