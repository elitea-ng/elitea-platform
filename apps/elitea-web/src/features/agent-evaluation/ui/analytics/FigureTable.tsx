/** One titled table of the Analytics page, on the shared `GridTable`. */
import { useId, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { GridTable, GridTableBody, GridTableHeader, GridTableRow, useResponsiveColumns } from '@/shared/ui/grid-table';
import type { GridTableColumn } from '@/shared/ui/grid-table';

const rootSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1, minWidth: 0 };
const titleSx: SxProps<Theme> = { color: 'role.text' };
// A narrow window scrolls the table, not the page.
const scrollSx: SxProps<Theme> = { overflowX: 'auto', '& table': { minWidth: '40rem' } };

export interface FigureTableProps<Row> {
  readonly title: string;
  readonly columns: readonly GridTableColumn<Row>[];
  readonly rows: readonly Row[];
  readonly rowKey: (row: Row) => string;
  readonly emptyMessage: string;
  readonly testId: string;
}

export function FigureTable<Row>({ title, columns, rows, rowKey, emptyMessage, testId }: FigureTableProps<Row>): ReactNode {
  const titleId = useId();
  const { visibleColumns, gridTemplateColumns } = useResponsiveColumns<Row>({ columns });
  return (
    <Box component="section" aria-labelledby={titleId} sx={rootSx}>
      <Typography id={titleId} variant="labelMedium" component="h2" sx={titleSx}>
        {title}
      </Typography>
      <Box sx={scrollSx}>
        <GridTable isEmpty={rows.length === 0} emptyMessage={emptyMessage} data-testid={testId}>
          <GridTableHeader columns={visibleColumns} gridTemplateColumns={gridTemplateColumns} />
          <GridTableBody>
            {rows.map((row) => (
              <GridTableRow
                key={rowKey(row)}
                row={row}
                rowKey={rowKey(row)}
                columns={visibleColumns}
                gridTemplateColumns={gridTemplateColumns}
                cellTestIdPrefix={`${testId}-${rowKey(row)}`}
              />
            ))}
          </GridTableBody>
        </GridTable>
      </Box>
    </Box>
  );
}
