/**
 * The frame of every table in the management console (ADR-0062 decision 4, issue 4789).
 *
 * From top to bottom: an optional bar (search, filters, the main action), the
 * table with its header, rows and one loading, empty and error state, and the
 * pager. The table itself is the shared `DataTable`; this frame only fixes the
 * places, so no page invents its own.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { DataTable, type DataTableProps } from '@/shared/ui/grid-table';

import { AdminPager, type AdminPagerProps } from './AdminPager';

/** What sits above the table: search and filters at the start, the main action at the end. */
export interface AdminTableBar {
  readonly search?: ReactNode;
  readonly filters?: ReactNode;
  readonly action?: ReactNode;
}

export interface AdminTableProps<Row> extends DataTableProps<Row> {
  readonly bar?: AdminTableBar | undefined;
  /** For a list that pages on the server (limit and offset); absent for a list that shows all its rows. */
  readonly pager?: AdminPagerProps | undefined;
}

export function AdminTable<Row>({ bar, pager, ...table }: AdminTableProps<Row>): ReactNode {
  const hasBar =
    bar !== undefined && (bar.search !== undefined || bar.filters !== undefined || bar.action !== undefined);
  return (
    <Box sx={frameSx}>
      {hasBar ? (
        <Box sx={barSx}>
          {bar.search}
          {bar.filters}
          {bar.action === undefined ? null : <Box sx={{ marginInlineStart: 'auto' }}>{bar.action}</Box>}
        </Box>
      ) : null}
      <DataTable {...table} />
      {pager === undefined || table.error !== undefined ? null : <AdminPager {...pager} />}
    </Box>
  );
}

const frameSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: 1.5,
  flex: 1,
  minHeight: 0,
  minWidth: 0,
};

const barSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 1.5 };
