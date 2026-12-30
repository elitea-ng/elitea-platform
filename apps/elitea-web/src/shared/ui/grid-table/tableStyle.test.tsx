import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';

import { DEFAULT_BRAND_PACK, buildEliteaTheme } from '@/shared/brand';

import { chosenRowFill, chosenRowForcedColors, chosenRowInk } from '../lib/rowFill';
import { renderWithTheme } from '../lib/testTheme';
import { StatusChip } from '../status-chip';
import { DataTable, GridTableRow, gridRowPlateSx, plainTableSx } from '.';

/** Every value the rules that match an element declare for a property: jsdom computes no border that reads a `var()`. */
const declared = (element: Element, property: string): string[] =>
  Array.from(document.styleSheets)
    .flatMap((sheet) => Array.from(sheet.cssRules))
    .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && rule.style.getPropertyValue(property) !== '')
    .filter((rule) => element.matches(rule.selectorText))
    .map((rule) => rule.style.getPropertyValue(property));

/** The weight of a selector: classes and states, then elements. */
const weight = (selector: string): number =>
  (selector.match(/[.:]/g)?.length ?? 0) * 100 + (selector.match(/(?<=^|[\s>])[a-z]+/g)?.length ?? 0);

/** The fills that the rules give a row under the pointer, the one that wins last: jsdom has no pointer. */
const hoverFills = (testId: string): string[] =>
  Array.from(document.styleSheets)
    .flatMap((sheet) => Array.from(sheet.cssRules))
    .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && rule.style.getPropertyValue('background-color') !== '')
    .flatMap((rule) =>
      rule.selectorText
        .split(',')
        .map((selector) => selector.trim())
        .filter((selector) => !selector.includes('::') && screen.getByTestId(testId).matches(selector.replaceAll(':hover', '')))
        .map((selector) => ({ weight: weight(selector), fill: rule.style.getPropertyValue('background-color') })),
    )
    .toSorted((a, b) => a.weight - b.weight)
    .map(({ fill }) => fill);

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

  it('takes the fill of MUI off a hovered row of a classic table, and leaves the fill that a screen gives its row', () => {
    renderWithTheme(
      <Table sx={plainTableSx}>
        <TableBody>
          <TableRow hover data-testid="hovered">
            <TableCell>Ada</TableCell>
          </TableRow>
          <TableRow data-testid="group" sx={{ backgroundColor: 'background.paper' }}>
            <TableCell>Group</TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );
    expect(hoverFills('hovered').some((fill) => fill.includes('action-hover'))).toBe(true);
    expect(hoverFills('hovered').at(-1)).toBe('transparent');
    expect(hoverFills('group').at(-1)).toContain('background-paper');
  });

  it('paints a chosen row stronger than a hovered one, and keeps the plate off the rules', () => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    const grid = gridRowPlateSx(theme);
    const chosen = chosenRowFill(theme);
    expect(grid['&::before']).toMatchObject({ insetBlock: '0.125rem', zIndex: -1 });
    expect(chosen).toMatch(/^color-mix\(in srgb, var\(--el-palette-role-textMuted.*\) 14%, transparent\)$/);
    expect(grid['&[data-selected="true"]::before, &[data-selected="true"]:hover::before']).toEqual({ backgroundColor: chosen });
    expect(grid['&:hover::before'].backgroundColor).toContain('--el-palette-role-hover');
    // Forced colours drop the plate, so a chosen row has an outline there; a status on it takes more of the text colour.
    expect(grid['&[data-selected="true"]']).toEqual({ ...chosenRowInk, ...chosenRowForcedColors });
  });

  it('writes the focus ring of a row after the outline of a chosen one, so forced colours show the focus', () => {
    renderWithTheme(
      <table>
        <tbody>
          <GridTableRow row={{ name: 'Ada' }} columns={[{ field: 'name', label: 'Name' }]} gridTemplateColumns="1fr" selected onClick={() => {}} data-testid="row" />
        </tbody>
      </table>,
    );
    const name = `.${Array.from(screen.getByTestId('row').classList).at(-1) ?? ''}`;
    const outlines = Array.from(document.styleSheets)
      .flatMap((sheet) => Array.from(sheet.cssRules))
      .map((rule) => rule.cssText)
      .filter((text) => text.includes(name) && text.includes('outline'));
    expect(outlines).toHaveLength(2);
    expect(outlines[0]).toContain('forced-colors');
    expect(outlines[1]).toContain(':focus-visible');
  });

  it('leaves the position of a cell to the screen: a sticky one stays sticky', () => {
    renderWithTheme(
      <Table sx={plainTableSx}>
        <TableBody>
          <TableRow>
            <TableCell data-testid="cell">Ada</TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );
    const cell = screen.getByTestId('cell');
    const placed = Array.from(document.styleSheets)
      .flatMap((sheet) => Array.from(sheet.cssRules))
      .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && rule.style.position === 'relative' && cell.matches(rule.selectorText));
    expect(placed).not.toEqual([]);
    for (const rule of placed) expect(rule.selectorText).toContain(':where(');
  });

  it('dims a muted row, and leaves a status in it at full colour, also in a cell with other text', () => {
    renderWithTheme(
      <DataTable
        label="People"
        columns={[
          { field: 'name', label: 'Name', render: (row) => <span data-testid="name">{row.name}</span> },
          {
            field: 'status',
            label: 'Status',
            render: () => (
              <div>
                <StatusChip tone="warning" label="Suspended" data-testid="status" />
                <p data-testid="note">Since May</p>
              </div>
            ),
          },
        ]}
        rows={[{ id: '1', name: 'Ada' }]}
        getRowKey={(row) => row.id}
        isRowMuted={() => true}
      />,
    );
    const dimming = Array.from(document.styleSheets)
      .flatMap((sheet) => Array.from(sheet.cssRules))
      .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && rule.style.opacity === '0.55' && rule.selectorText.includes('data-muted'))
      .map((rule) => rule.selectorText)
      .join(', ');
    const dimmed = (testId: string): number => {
      let count = 0;
      for (let at: Element | null = screen.getByTestId(testId); at !== null; at = at.parentElement) if (at.matches(dimming)) count += 1;
      return count;
    };
    expect({ name: dimmed('name'), status: dimmed('status'), note: dimmed('note') }).toEqual({ name: 1, status: 0, note: 1 });
  });
});
