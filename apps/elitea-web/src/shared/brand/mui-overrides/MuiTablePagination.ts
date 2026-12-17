import type { EliteaComponents } from '../theme-types';
import { typeScale } from '../typeScale';

/**
 * `MuiTablePagination` (R-T12). Ported from `MainTheme.js:252-273`. The
 * baseline's bare `fontSize: '0.75rem'` (root, menuItem) is R-T11's exact
 * target case; `labelSmall`'s size (also `0.75rem`, same rung of the modular
 * scale) replaces it via a member-expression read, which is not a literal
 * and so is not the "invented, untracked size" the rule exists to catch.
 */
export const MuiTablePagination: EliteaComponents['MuiTablePagination'] = {
  styleOverrides: {
    root: ({ theme }) => ({
      fontSize: theme.typography.labelSmall.fontSize,
      color: theme.vars.palette.text.default,
      '& .MuiTablePagination-select.MuiSelect-standard': {
        color: theme.vars.palette.text.default,
      },
    }),
    selectLabel: ({ theme }) => ({
      ...typeScale(theme.typography.labelSmall),
      color: theme.vars.palette.text.button.disabled,
    }),
    displayedRows: ({ theme }) => ({
      ...typeScale(theme.typography.labelSmall),
      color: theme.vars.palette.text.default,
    }),
    menuItem: ({ theme }) => ({
      fontSize: theme.typography.labelSmall.fontSize,
    }),
    // The previous and next buttons in one row. MUI's actions container is a
    // plain block, which lays out inline icon buttons side by side; this
    // theme's `MuiIconButton` is `display: flex` (block level), so without a
    // flex row here the two arrows stacked one above the other (issue 3971
    // review, the Inventory Entities footer).
    actions: ({ theme }) => ({
      display: 'flex',
      alignItems: 'center',
      gap: theme.spacing(0.5),
    }),
  },
};
