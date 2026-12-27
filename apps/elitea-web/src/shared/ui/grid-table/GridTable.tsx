import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { useScrollAccess } from '@/shared/ui/lib/useScrollAccess';

export interface GridTableProps {
  /** `GridTableHeader`, then `GridTableBody`. */
  readonly children: ReactNode;
  /** Shows `loadingMessage` in place of the table. */
  readonly isLoading?: boolean;
  /** Shows `emptyMessage` in place of the table. */
  readonly isEmpty?: boolean;
  readonly emptyMessage?: ReactNode;
  readonly loadingMessage?: ReactNode;
  /** The accessible name of the table. */
  readonly label?: string | undefined;
  readonly 'data-testid'?: string | undefined;
}

/**
 * The shared table of ELITEA NG (ADR-0062 decision 4, the table family; D35:
 * the legacy `GridTable`, not a new design). Ported from
 * `apps/elitea-ui/src/[fsd]/entities/grid-table/ui/GridTableContainer.jsx`:
 * the loading and the empty message in place of the table, and a `12px` gap
 * between the header bar and the rows (scale step 1.5).
 *
 * The parts are composed by the screen, as in the legacy app:
 *
 *   <GridTable isEmpty={rows.length === 0} emptyMessage="No tokens">
 *     <GridTableHeader columns={…} gridTemplateColumns={…} sort={…} onSort={…} />
 *     <GridTableBody>{rows.map((row) => <GridTableRow key={…} row={row} … />)}</GridTableBody>
 *   </GridTable>
 *
 * The elements are `table`, `thead`, `tbody`, `tr`, `th` and `td` drawn as a
 * CSS grid, so a screen reader reads a table (the legacy one was `div`s).
 * Pagination is `EntityListPagination`, the port of `GridTablePagination`.
 *
 * Deviations from the baseline: no `toolbar` slot and no outer padding — the
 * page frame owns both; the messages are `bodyMedium` in `role.textMuted`.
 */
/**
 * The roles a table has by its tags, written out. The rows are `display: grid`,
 * and a browser may drop the table meaning of an element whose display is
 * changed, so the roles are stated; they are spread because the lint rule that
 * prefers the tag cannot see the case it exists for.
 */
const TABLE_ROLE = { role: 'table' } as const;
const ROWGROUP_ROLE = { role: 'rowgroup' } as const;

export function GridTable({
  children,
  isLoading = false,
  isEmpty = false,
  emptyMessage = t('shared.ui.gridTable.empty', 'No data'),
  loadingMessage = t('shared.ui.gridTable.loading', 'Loading...'),
  label,
  'data-testid': dataTestId,
}: GridTableProps): ReactNode {
  if (isLoading || isEmpty) {
    return (
      // The loading box is not the table: a journey that waits for the table must not find it.
      <Box data-testid={isLoading && dataTestId !== undefined ? `${dataTestId}-loading` : dataTestId} sx={stateSx}>
        <Typography variant="bodyMedium" sx={messageSx}>
          {isLoading ? loadingMessage : emptyMessage}
        </Typography>
      </Box>
    );
  }
  return (
    <Box component="table" {...TABLE_ROLE} aria-label={label} data-testid={dataTestId} sx={tableSx}>
      {children}
    </Box>
  );
}

export interface GridTableBodyProps {
  /** `GridTableRow`s. */
  readonly children: ReactNode;
  readonly 'data-testid'?: string | undefined;
  /** The name of the scroll area, for a keyboard user who reaches it. */
  readonly label?: string | undefined;
}

/**
 * The rows. Ported from `GridTableBody.jsx`: a column that scrolls when the
 * table is given less height than its rows. No `minHeight` default: the
 * legacy `20rem` kept the pagination low on a short page; a page that wants
 * it sets the height of the table's parent.
 */
export function GridTableBody({ children, 'data-testid': dataTestId, label }: GridTableBodyProps): ReactNode {
  const scroll = useScrollAccess(label);
  return (
    <Box component="tbody" ref={scroll.ref} {...ROWGROUP_ROLE} {...scroll.props} data-testid={dataTestId} sx={bodySx}>
      {children}
    </Box>
  );
}

const tableSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: 1.5,
  width: '100%',
  minHeight: 0,
  flex: 1,
  borderCollapse: 'separate',
};

const bodySx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  flex: 1,
  minHeight: 0,
  overflow: 'auto',
};

// The colour is in `sx`: Typography's `color` prop takes palette keys only, so
// `color="role.textMuted"` there would write no CSS.
const messageSx: SxProps<Theme> = { color: 'role.textMuted' };

const stateSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', justifyContent: 'center', padding: 6 };
