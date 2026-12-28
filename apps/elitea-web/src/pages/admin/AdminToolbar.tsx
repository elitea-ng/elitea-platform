/**
 * The bar above every list of the management console (issue 4789): the search
 * field with its icon, a fixed width, at the start; then the filters; then the
 * page's own actions at the end. The bar wraps, so on a narrow window nothing is
 * cut off or pushed under the menu.
 *
 * Order on a page: title, description, tabs, this bar, the table.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

/** The width of every search field of the console. */
export const ADMIN_SEARCH_WIDTH = '20rem';

export interface AdminToolbarProps {
  /** A `SimpleSearchBar`: it fills the slot, which has the one width. */
  readonly search?: ReactNode;
  readonly filters?: ReactNode;
  readonly actions?: ReactNode;
}

export function AdminToolbar({ search, filters, actions }: AdminToolbarProps): ReactNode {
  if (search === undefined && filters === undefined && actions === undefined) return null;
  return (
    <Box sx={barSx} data-testid="admin-toolbar">
      {search === undefined ? null : <Box sx={searchSx}>{search}</Box>}
      {filters}
      {actions === undefined ? null : <Box sx={actionsSx}>{actions}</Box>}
    </Box>
  );
}

const barSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 1.5, minWidth: 0 };

// `flex: 0 1 20rem` with `maxWidth: 100%`: the field is 20rem wide and shrinks to the window, never past it.
const searchSx: SxProps<Theme> = { flex: `0 1 ${ADMIN_SEARCH_WIDTH}`, minWidth: 0, maxWidth: '100%' };

const actionsSx: SxProps<Theme> = {
  display: 'flex',
  flexWrap: 'wrap',
  alignItems: 'center',
  gap: 1,
  marginInlineStart: 'auto',
  minWidth: 0,
};
