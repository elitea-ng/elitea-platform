/**
 * The look of a console table, in one place (issue 4789): the header bar, the
 * row height, the divider and the text. `GridTableHeader` and `GridTableRow`
 * read these constants; a table that cannot be a `DataTable` (the permission
 * matrix, the audit traces with their nested rows) puts `plainTableSx` on its
 * `<Table>` and looks the same.
 */
import type { SxProps, Theme } from '@mui/material/styles';
import { tableRowClasses } from '@mui/material/TableRow';

import { chosenRowFill, chosenRowForcedColors, chosenRowInk } from '../lib/rowFill';

/** The header bar. */
export const TABLE_HEADER_HEIGHT = '2.25rem';
/** The least height of a row. */
export const TABLE_ROW_MIN_HEIGHT = '2.5rem';
/** The rule between rows and under the header. */
export const TABLE_RULE_WIDTH = '0.0625rem';

/** The rounded plate of a hovered or chosen row; it lies between the rules and never touches them. */
const plateSx = {
  content: '""',
  position: 'absolute',
  insetInline: 0,
  insetBlock: '0.125rem',
  zIndex: -1,
  transition: 'background-color 0.2s ease',
} as const;

/** The plate of a row that is a CSS grid (`GridTableRow`). */
export const gridRowPlateSx = (theme: Theme) => ({
  position: 'relative',
  isolation: 'isolate',
  '&::before': { ...plateSx, borderRadius: theme.vars.shape.radiusSm },
  '&:hover::before': { backgroundColor: theme.vars.palette.role.hover },
  '&[data-selected="true"]::before, &[data-selected="true"]:hover::before': { backgroundColor: chosenRowFill(theme) },
  '&[data-selected="true"]': { ...chosenRowInk, ...chosenRowForcedColors },
});

/** The states in which a MUI `TableRow` paints itself. */
const MUI_ROW_FILL = [`.${tableRowClasses.hover}:hover`, `.${tableRowClasses.selected}`, `.${tableRowClasses.selected}:hover`]
  .map((state) => `& tbody tr${state}`)
  .join(', ');

/** The same plate in a classic table, drawn by its cells: a pseudo-element of a `<tr>` takes a column of its own. */
const cellPlateSx = (theme: Theme) => ({
  // Only MUI's own fill of a hovered or chosen `TableRow` goes: a fill that a screen gives a row with no `hover` (a group of rows) stays.
  [MUI_ROW_FILL]: { backgroundColor: 'transparent' },
  // `:where()` adds no weight, so a cell that a screen makes sticky stays sticky.
  '& :where(tbody tr > *)': { position: 'relative', isolation: 'isolate' },
  '& tbody tr > *::before': plateSx,
  // The first and the last cell of a row, be it a `th` or a `td` (`:first-of-type` would match one of each).
  '& tbody tr > *:not(* + *)::before': {
    borderStartStartRadius: theme.vars.shape.radiusSm,
    borderEndStartRadius: theme.vars.shape.radiusSm,
  },
  '& tbody tr > *:not(:has(+ *))::before': {
    borderStartEndRadius: theme.vars.shape.radiusSm,
    borderEndEndRadius: theme.vars.shape.radiusSm,
  },
  '& tbody tr:hover > *::before': { backgroundColor: theme.vars.palette.role.hover },
  '& tbody tr.Mui-selected > *::before, & tbody tr.Mui-selected:hover > *::before': { backgroundColor: chosenRowFill(theme) },
  '& tbody tr.Mui-selected': { ...chosenRowInk, ...chosenRowForcedColors },
});

/**
 * A classic `<table>` drawn like a `DataTable`: a quiet header of muted
 * `labelMedium` text with one `role.border` rule under it, rows of the
 * same height with a `role.border` rule under each and `role.hover` under the
 * pointer. Selectors name elements and the state classes of a row, never the inner classes of MUI.
 */
export const plainTableSx: SxProps<Theme> = (theme: Theme) => ({
  borderCollapse: 'separate',
  borderSpacing: 0,
  '& thead th': {
    height: TABLE_HEADER_HEIGHT,
    paddingY: 0.5,
    paddingX: 1,
    color: theme.vars.palette.role.textMuted,
    borderBottom: `${TABLE_RULE_WIDTH} solid ${theme.vars.palette.role.border}`,
    whiteSpace: 'nowrap',
    ...theme.typography.labelMedium,
  },
  '& tbody td, & tbody th': {
    minHeight: TABLE_ROW_MIN_HEIGHT,
    paddingY: 1,
    paddingX: 1,
    color: theme.vars.palette.role.text,
    borderBottom: `${TABLE_RULE_WIDTH} solid ${theme.vars.palette.role.border}`,
    ...theme.typography.bodyMedium,
  },
  '& tbody tr:last-of-type td, & tbody tr:last-of-type th': { borderBottom: 'none' },
  ...cellPlateSx(theme),
});
