/**
 * One table for the console (issue 4789, ADR-0062 decision 4): a page in
 * `pages/admin` draws its list with the shared `DataTable` (`GridTable`), not
 * with a MUI `Table` or a `DataGrid` of its own. Before it, 37 components drew
 * a table three ways, with three row heights, three headers and three empty
 * states.
 *
 * The scan reads the sources under `pages/admin` and lists the files that
 * import a MUI table part or the DataGrid. The lists below are exact: a new
 * file is refused, and a file that moves over must leave its list, so a list
 * cannot go stale.
 */
import { readFileSync, readdirSync } from 'node:fs';
import { join, relative } from 'node:path';

import { describe, expect, it } from 'vitest';

const ADMIN_DIR = join(process.cwd(), 'src/pages/admin');

/**
 * Files that keep a DataGrid, each with the function `DataTable` cannot give
 * with little code. None today: every console list that had one moved over.
 */
const DATA_GRID_KEPT: Readonly<Record<string, string>> = {};

/** Files that keep a MUI table on purpose, each with its reason. */
const PLAIN_TABLE_KEPT: Readonly<Record<string, string>> = {
  'PermissionMatrix.tsx':
    'A matrix of permissions by role with group rows that open, not a list; it keeps its layout and takes its look from `plainTableSx`.',
  'PermissionMatrixRows.tsx': 'The rows of the permission matrix above.',
  'AuditTableParts.tsx':
    'The sortable header cell shared by the two audit trace tables, which keep a plain table (see AuditTraceTable). Each trace row opens to a nested table of its spans; `GridTable` has no detail rows. It takes its look from `plainTableSx`.',
  'AuditTraceTable.tsx':
    'Each trace row opens to a nested table of its spans; `GridTable` has no detail rows. It takes its look from `plainTableSx`.',
  'AuditSpanTable.tsx': 'The span rows of an audit trace, drawn in the detail row of the table above.',
};

/** Files that use the bare `GridTable` parts instead of `DataTable`; none today. */
const RAW_GRID_KEPT: Readonly<Record<string, string>> = {};

const TABLE_PARTS = 'Table|TableBody|TableCell|TableContainer|TableFooter|TableHead|TableRow|TableSortLabel';

/** Comments may name the parts; only code imports them. */
function withoutComments(source: string): string {
  return source.replaceAll(/\/\*[\s\S]*?\*\//gu, '').replaceAll(/^\s*\/\/.*$/gmu, '');
}

function importsDataGrid(source: string): boolean {
  return /from\s+['"]@mui\/x-data-grid(?:-pro|-premium)?(?:\/[^'"]*)?['"]/u.test(withoutComments(source));
}

function importsPlainTable(source: string): boolean {
  const code = withoutComments(source);
  const direct = new RegExp(`from\\s+['"]@mui/material/(?:${TABLE_PARTS})['"]`, 'u').test(code);
  const named = new RegExp(
    `import\\s*\\{[^}]*\\b(?:${TABLE_PARTS})\\b[^}]*\\}\\s*from\\s*['"]@mui/material['"]`,
    'u',
  ).test(code);
  return direct || named;
}

/** The bare parts of the grid table; a page draws its list with `DataTable`. */
function importsRawGridTable(source: string): boolean {
  const imports = withoutComments(source).matchAll(
    /import\s*\{([^}]*)\}\s*from\s*['"]@\/shared\/ui\/grid-table(?:\/[^'"]*)?['"]/gu,
  );
  return [...imports].some((match) =>
    /\bGridTable(?:Header|Row|Body)?\b/u.test((match[1] ?? '').replaceAll(/\btype\s+\w+/gu, '')),
  );
}

function sources(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return entry.name === '__tests__' ? [] : sources(path);
    return /\.tsx?$/u.test(entry.name) && !/\.(?:test|stories)\.tsx?$/u.test(entry.name) ? [path] : [];
  });
}

function namesWhere(test: (source: string) => boolean): string[] {
  return sources(ADMIN_DIR)
    .filter((file) => test(readFileSync(file, 'utf8')))
    .map((file) => relative(ADMIN_DIR, file))
    .sort();
}

describe('console tables', () => {
  it('scans the whole folder', () => {
    // A scan of nothing would pass.
    expect(sources(ADMIN_DIR).length).toBeGreaterThan(150);
  });

  it('keeps a DataGrid only where the list says why', () => {
    expect(namesWhere(importsDataGrid)).toEqual(Object.keys(DATA_GRID_KEPT).sort());
  });

  it('keeps a plain MUI table only where the list says why', () => {
    expect(namesWhere(importsPlainTable)).toEqual(Object.keys(PLAIN_TABLE_KEPT).sort());
  });

  it('draws every list with DataTable, not the bare GridTable parts', () => {
    expect(namesWhere(importsRawGridTable)).toEqual(Object.keys(RAW_GRID_KEPT).sort());
  });

  it('gives a reason for every kept file', () => {
    for (const reason of [
      ...Object.values(DATA_GRID_KEPT),
      ...Object.values(PLAIN_TABLE_KEPT),
      ...Object.values(RAW_GRID_KEPT),
    ]) {
      expect(reason.length).toBeGreaterThan(20);
    }
  });

  it('sees the shapes an import of a table takes, and not a mention of one', () => {
    expect(importsDataGrid(`import { DataGrid } from '@mui/x-data-grid';`)).toBe(true);
    expect(importsDataGrid(`import type { GridColDef } from '@mui/x-data-grid-pro';`)).toBe(true);
    expect(importsDataGrid(`// import { DataGrid } from '@mui/x-data-grid';`)).toBe(false);
    expect(importsPlainTable(`import TableRow from '@mui/material/TableRow';`)).toBe(true);
    expect(importsPlainTable(`import { Box, TableCell } from '@mui/material';`)).toBe(true);
    expect(importsPlainTable(`/** a MUI Table is not used */ import Box from '@mui/material/Box';`)).toBe(false);
    expect(importsRawGridTable(`import { GridTable, GridTableRow } from '@/shared/ui/grid-table';`)).toBe(true);
    expect(importsRawGridTable(`import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';`)).toBe(
      false,
    );
    expect(importsPlainTable(`import { DataTable } from '@/shared/ui/grid-table';`)).toBe(false);
  });
});
