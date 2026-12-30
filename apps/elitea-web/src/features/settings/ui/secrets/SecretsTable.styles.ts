/**
 * SecretsTable styles — shared between table and row components.
 */
import type { SxProps, Theme } from '@mui/material/styles';

export const tableStyles: Record<string, SxProps<Theme>> = {
  container: {
    flex: 1,
    height: '100%',
    overflow: 'auto',
    display: 'flex',
    flexDirection: 'column',
  },
  actionsContainer: {
    display: 'flex',
    gap: '0.125rem',
    justifyContent: 'flex-end',
    alignItems: 'center',
  },
  actionButton: {
    padding: '0.375rem',
    minWidth: 0,
  },
  skeletonContainer: {
    padding: 1,
  },
  skeleton: {
    marginBottom: 0.5,
  },
  dataGrid: {
    border: 'none',
    // With zero rows the grid would otherwise collapse to its header inside
    // the flex column and hide the "No secrets" overlay entirely.
    minHeight: '12rem',
  },
  noRowsOverlay: {
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'center',
    height: '100%',
  },
  /* Failed list (SecretsLoadError) — sits where the grid would. */
  loadError: {
    display: 'flex',
    flexDirection: 'column',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 2,
    minHeight: '12rem',
  },
  /* Pagination footer */
  pagination: {
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 2,
    py: 1.5,
    px: 0,
  },
  pageSizeSelector: {
    display: 'flex',
    alignItems: 'center',
    gap: 1,
    // The pagination role is labelSmall, as MuiTablePagination (spec §2).
    typography: 'labelSmall',
    color: 'role.text',
  },
  pageInfo: {
    color: 'role.text',
  },
};
