/**
 * The look of a console table, in one place (issue 4789): the header bar, the
 * row height, the divider and the text. `GridTableHeader` and `GridTableRow`
 * read these constants; a table that cannot be a `DataTable` (the permission
 * matrix, the audit traces with their nested rows) puts `plainTableSx` on its
 * `<Table>` and looks the same.
 */
import type { SxProps, Theme } from '@mui/material/styles';

/** The header bar. */
export const TABLE_HEADER_HEIGHT = '2.25rem';
/** The least height of a row. */
export const TABLE_ROW_MIN_HEIGHT = '2.5rem';
/** The rule between rows and around the header. */
export const TABLE_RULE_WIDTH = '0.0625rem';

/**
 * A classic `<table>` drawn like a `DataTable`: the header on `role.hover`
 * with a `role.border` outline, `labelMedium` muted header text, rows of the
 * same height with a `role.border` rule under each and `role.hover` under the
 * pointer. Selectors name elements, never MUI classes.
 */
export const plainTableSx: SxProps<Theme> = (theme: Theme) => ({
  borderCollapse: 'separate',
  borderSpacing: 0,
  '& thead th': {
    height: TABLE_HEADER_HEIGHT,
    paddingY: 0.5,
    paddingX: 1.5,
    backgroundColor: theme.vars.palette.role.hover,
    color: theme.vars.palette.role.textMuted,
    borderTop: `${TABLE_RULE_WIDTH} solid ${theme.vars.palette.role.border}`,
    borderBottom: `${TABLE_RULE_WIDTH} solid ${theme.vars.palette.role.border}`,
    whiteSpace: 'nowrap',
    ...theme.typography.labelMedium,
  },
  '& thead th:first-of-type': {
    borderInlineStart: `${TABLE_RULE_WIDTH} solid ${theme.vars.palette.role.border}`,
    borderStartStartRadius: theme.vars.shape.radiusMd,
    borderEndStartRadius: theme.vars.shape.radiusMd,
  },
  '& thead th:last-of-type': {
    borderInlineEnd: `${TABLE_RULE_WIDTH} solid ${theme.vars.palette.role.border}`,
    borderStartEndRadius: theme.vars.shape.radiusMd,
    borderEndEndRadius: theme.vars.shape.radiusMd,
  },
  '& tbody td, & tbody th': {
    minHeight: TABLE_ROW_MIN_HEIGHT,
    paddingY: 1,
    paddingX: 2,
    color: theme.vars.palette.role.text,
    borderBottom: `${TABLE_RULE_WIDTH} solid ${theme.vars.palette.role.border}`,
    ...theme.typography.bodyMedium,
  },
  '& tbody tr:last-of-type td, & tbody tr:last-of-type th': { borderBottom: 'none' },
  '& tbody tr:hover': { backgroundColor: theme.vars.palette.role.hover },
});
