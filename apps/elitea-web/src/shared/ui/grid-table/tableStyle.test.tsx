import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';

import { DEFAULT_BRAND_PACK, buildEliteaTheme } from '@/shared/brand';

import { chosenRowFill } from '../lib/rowFill';
import { renderWithTheme } from '../lib/testTheme';
import { DataTable, gridRowPlateSx, plainTableSx } from '.';

describe('plainTableSx', () => {
  it('gives a classic table the quiet header and the row rule of a DataTable', () => {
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
    // No box: one rule under the header, no fill and no rounded frame.
    const header = shared.parentElement as HTMLElement;
    for (const element of [plain, header]) {
      expect(getComputedStyle(element).borderBottom).toBe('0.0625rem solid var(--el-palette-role-border)');
      expect(getComputedStyle(element).backgroundColor).not.toContain('role-hover');
      expect(getComputedStyle(element).borderTopStyle).not.toBe('solid');
    }
  });

  it('paints a chosen row stronger than a hovered one, and keeps the plate off the rules', () => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    const grid = gridRowPlateSx(theme);
    const chosen = chosenRowFill(theme);
    expect(grid['&::before']).toMatchObject({ insetBlock: '0.125rem', zIndex: -1 });
    expect(chosen).toMatch(/^color-mix\(in srgb, var\(--el-palette-role-textMuted.*\) 14%, transparent\)$/);
    expect(grid['&[data-selected="true"]::before, &[data-selected="true"]:hover::before']).toEqual({ backgroundColor: chosen });
    expect(grid['&:hover::before'].backgroundColor).toContain('--el-palette-role-hover');
  });
});
