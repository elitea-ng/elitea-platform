import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';

import { renderWithTheme } from '../lib/testTheme';
import { DataTable, plainTableSx } from '.';

describe('plainTableSx', () => {
  it('gives a classic table the header height and the row rule of a DataTable', () => {
    renderWithTheme(
      <>
        <Table sx={plainTableSx} aria-label="classic">
          <TableHead>
            <TableRow>
              <TableCell>Name</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            <TableRow>
              <TableCell>Ada</TableCell>
            </TableRow>
          </TableBody>
        </Table>
        <DataTable
          label="shared"
          columns={[{ field: 'n', label: 'Name', render: (r: { n: string }) => r.n }]}
          rows={[{ n: 'Ada' }]}
          getRowKey={(r) => r.n}
        />
      </>,
    );
    const plain = within(screen.getByRole('table', { name: 'classic' })).getByRole('columnheader');
    const shared = within(screen.getByRole('table', { name: 'shared' })).getByRole('columnheader');
    expect(getComputedStyle(plain).height).toBe('36px');
    expect(getComputedStyle(plain).backgroundColor).toBe('var(--el-palette-role-hover)');
    expect(getComputedStyle(shared.parentElement as HTMLElement).backgroundColor).toBe('var(--el-palette-role-hover)');
  });
});
