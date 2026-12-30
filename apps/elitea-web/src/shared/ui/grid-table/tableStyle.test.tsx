import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';

import { DEFAULT_BRAND_PACK, buildEliteaTheme } from '@/shared/brand';

import { chosenRowFill, chosenRowForcedColors } from '../lib/rowFill';
import { renderWithTheme } from '../lib/testTheme';
import { DataTable, gridRowPlateSx, plainTableSx } from '.';

/** Every value the rules that match an element declare for a property: jsdom computes no border that reads a `var()`. */
const declared = (element: Element, property: string): string[] =>
  Array.from(document.styleSheets)
    .flatMap((sheet) => Array.from(sheet.cssRules))
    .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && rule.style.getPropertyValue(property) !== '')
    .filter((rule) => element.matches(rule.selectorText))
    .map((rule) => rule.style.getPropertyValue(property));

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
      expect(declared(element, 'border-bottom')).toContain('0.0625rem solid var(--el-palette-role-border)');
      expect(getComputedStyle(element).backgroundColor).not.toContain('role-hover');
      expect(declared(element, 'border')).toEqual([]);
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
    // Forced colours drop the plate, so a chosen row has an outline there.
    expect(grid['&[data-selected="true"]']).toEqual(chosenRowForcedColors);
  });
});
