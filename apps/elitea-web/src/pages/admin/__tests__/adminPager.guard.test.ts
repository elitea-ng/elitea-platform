/**
 * No admin page draws its own Previous/Next pair (issue 4198): a paged list
 * uses `AdminPager`, so every list reads the same, hides its pager when
 * everything fits, and recovers alike. Before it, ten pages had ten pagers.
 *
 * The scan reads the sources under `pages/admin` and flags a file that spells
 * both words as a label, or uses a pagination part of MUI.
 */
import { readFileSync, readdirSync } from 'node:fs';
import { join, relative } from 'node:path';

import { describe, expect, it } from 'vitest';

const ADMIN_DIR = join(process.cwd(), 'src/pages/admin');

/** The one component that may draw the pair. */
const PAGER = 'AdminPager.tsx';

/**
 * The audit trail and its drawer keep the pager of their own cursor model,
 * which issue 4198 leaves out. Not a place to add a page that has a total.
 */
const CURSOR_LISTS = ['AuditDrawerParts.tsx', 'AuditTrail.tsx'];

/** Comments may name the buttons; only code draws them. */
function withoutComments(source: string): string {
  return source.replaceAll(/\/\*[\s\S]*?\*\//gu, '').replaceAll(/^\s*\/\/.*$/gmu, '');
}

/** `word` as a whole label: a string literal, or the text between two tags. */
function hasLabel(code: string, word: string): boolean {
  return new RegExp(`['"\`>]\\s*${word}(?: page)?\\s*['"\`<]`, 'u').test(code);
}

function drawsItsOwnPager(source: string): boolean {
  const code = withoutComments(source);
  const pair = hasLabel(code, '(?:Previous|Prev)') && hasLabel(code, 'Next');
  return pair || /@mui\/material\/(?:Table)?Pagination\b/u.test(code);
}

function sources(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return entry.name === '__tests__' ? [] : sources(path);
    return /\.tsx?$/u.test(entry.name) && !/\.test\.tsx?$/u.test(entry.name) ? [path] : [];
  });
}

describe('admin pagers', () => {
  it('only AdminPager draws a Previous/Next pair', () => {
    const files = sources(ADMIN_DIR);
    // A scan of nothing would pass.
    expect(files.length).toBeGreaterThan(150);
    const found = files
      .filter((file) => drawsItsOwnPager(readFileSync(file, 'utf8')))
      .map((file) => relative(ADMIN_DIR, file))
      .sort();
    // Exact, so the scan is known to see a real pair, and a cursor list that
    // stops drawing its own leaves the list above.
    expect(found).toEqual([PAGER, ...CURSOR_LISTS].sort());
  });

  it('sees the shapes a hand-written pager takes, and not a mention of one', () => {
    expect(drawsItsOwnPager(`<Button>{t('x.previous', 'Previous')}</Button><Button>{t('x.next', 'Next')}</Button>`)).toBe(true);
    expect(drawsItsOwnPager('<Button>\n  Previous\n</Button><Button>\n  Next\n</Button>')).toBe(true);
    expect(drawsItsOwnPager(`<IconButton aria-label="Previous page" /><IconButton aria-label="Next page" />`)).toBe(true);
    expect(drawsItsOwnPager(`import TablePagination from '@mui/material/TablePagination';`)).toBe(true);
    expect(drawsItsOwnPager(`/** "Previous" and "Next" */ const title = t('x', 'Previous packages');`)).toBe(false);
  });
});
