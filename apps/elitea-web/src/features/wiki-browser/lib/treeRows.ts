/**
 * The page tree as the rows on screen, and what each key does to them
 * (issue 3984). Pure, so the keyboard contract is tested without a DOM:
 *
 *   ↑ / ↓   move between visible rows
 *   ←       collapse a section; on a page, move to its section
 *   →       expand a section; on an expanded one, move to its first page
 *   Enter   open a page; toggle a section
 */
import type { WikiTree, WikiTreePage, WikiTreeSection } from './wikiTree';

export type TreeRow =
  | { readonly kind: 'section'; readonly section: WikiTreeSection; readonly expanded: boolean }
  | { readonly kind: 'page'; readonly page: WikiTreePage; readonly nested: boolean };

/** Wikis this size or smaller open with every section expanded. */
const AUTO_EXPAND_LIMIT = 200;

/**
 * The sections that start collapsed: none on a wiki of 200 pages or fewer;
 * on a bigger one every section but the one holding the open page.
 */
export function initialCollapsed(tree: WikiTree, activeId: string | null): Set<string> {
  if (tree.order.length <= AUTO_EXPAND_LIMIT) return new Set();
  const open = tree.order.find((page) => page.id === activeId)?.sectionId ?? null;
  return new Set(tree.sections.map((section) => section.id).filter((id) => id !== '' && id !== open));
}

/** The rows on screen. Pages outside any section are listed without a section row. */
export function visibleRows(tree: WikiTree, collapsed: ReadonlySet<string>): TreeRow[] {
  const rows: TreeRow[] = tree.overview === null ? [] : [{ kind: 'page', page: tree.overview, nested: false }];
  for (const section of tree.sections) {
    if (section.id === '') {
      rows.push(...section.pages.map((page): TreeRow => ({ kind: 'page', page, nested: false })));
      continue;
    }
    const expanded = !collapsed.has(section.id);
    rows.push({ kind: 'section', section, expanded });
    if (expanded) rows.push(...section.pages.map((page): TreeRow => ({ kind: 'page', page, nested: true })));
  }
  return rows;
}

export type TreeAction =
  | { readonly type: 'focus'; readonly index: number }
  | { readonly type: 'toggle'; readonly sectionId: string; readonly expand: boolean }
  | { readonly type: 'open'; readonly page: WikiTreePage }
  | null;

function sectionIndex(rows: readonly TreeRow[], sectionId: string | null): number {
  return rows.findIndex((row) => row.kind === 'section' && row.section.id === sectionId);
}

function onLeft(rows: readonly TreeRow[], row: TreeRow): TreeAction {
  if (row.kind === 'section') return row.expanded ? { type: 'toggle', sectionId: row.section.id, expand: false } : null;
  const parent = row.nested ? sectionIndex(rows, row.page.sectionId) : -1;
  return parent < 0 ? null : { type: 'focus', index: parent };
}

function onRight(row: TreeRow, index: number): TreeAction {
  if (row.kind !== 'section') return null;
  if (!row.expanded) return { type: 'toggle', sectionId: row.section.id, expand: true };
  return row.section.pages.length > 0 ? { type: 'focus', index: index + 1 } : null;
}

function onEnter(row: TreeRow): TreeAction {
  return row.kind === 'page'
    ? { type: 'open', page: row.page }
    : { type: 'toggle', sectionId: row.section.id, expand: !row.expanded };
}

/** What `key` does on row `index`; null when the key is not the tree's. */
export function treeKeyAction(key: string, rows: readonly TreeRow[], index: number): TreeAction {
  const row = rows[index];
  if (row === undefined) return rows.length > 0 && key === 'ArrowDown' ? { type: 'focus', index: 0 } : null;
  switch (key) {
    case 'ArrowDown':
      return index + 1 < rows.length ? { type: 'focus', index: index + 1 } : null;
    case 'ArrowUp':
      return index > 0 ? { type: 'focus', index: index - 1 } : null;
    case 'ArrowLeft':
      return onLeft(rows, row);
    case 'ArrowRight':
      return onRight(row, index);
    case 'Enter':
      return onEnter(row);
    default:
      return null;
  }
}

/** The page before and after `activeId` in reading order. */
export function neighbours(
  tree: WikiTree,
  activeId: string | null,
): { readonly previous: WikiTreePage | null; readonly next: WikiTreePage | null } {
  const index = tree.order.findIndex((page) => page.id === activeId);
  if (index < 0) return { previous: null, next: null };
  return { previous: tree.order[index - 1] ?? null, next: tree.order[index + 1] ?? null };
}
