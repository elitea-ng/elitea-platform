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

  it('leaves the row of a classic table no fill but the plate, though MUI fills a row with `hover`', () => {
    renderWithTheme(
      <Table sx={plainTableSx}>
        <TableBody>
          <TableRow hover>
            <TableCell>Ada</TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );
    const row = screen.getByRole('row');
    // jsdom has no pointer, so the rules that a hovered row matches are sorted here by weight: classes and states, then elements.
    const weight = (selector: string) => (selector.match(/[.:]/g)?.length ?? 0) * 100 + (selector.match(/(?<=^|[\s>])[a-z]+/g)?.length ?? 0);
    const fills = Array.from(document.styleSheets)
      .flatMap((sheet) => Array.from(sheet.cssRules))
      .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && rule.style.getPropertyValue('background-color') !== '')
      .flatMap((rule) =>
        rule.selectorText
          .split(',')
          .filter((selector) => !selector.includes('::') && row.matches(selector.replaceAll(':hover', '')))
          .map((selector) => ({ weight: weight(selector.trim()), fill: rule.style.getPropertyValue('background-color') })),
      )
      .toSorted((a, b) => a.weight - b.weight);
    expect(fills.filter(({ fill }) => fill !== 'transparent').length).toBeGreaterThan(0);
    expect(fills.at(-1)?.fill).toBe('transparent');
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
