/** The palette's rows and keys (issue 3988). */
import { describe, expect, it } from 'vitest';

import type { SearchPage } from './pageSections';
import type { ContentHit } from './searchIndex';
import { matchPages, searchKeyAction, searchRows } from './searchRows';

const page = (id: string, title: string, sectionTitle = ''): SearchPage => ({ id, key: `${id}.md`, title, sectionTitle, failed: false });
const PAGES = [page('a', 'Request handling outer'), page('b', 'Router'), page('c', 'Deploy', 'Operations')];
const HIT: ContentHit = { pageId: 'a', pageTitle: 'A', path: [], slug: 'x', heading: 'X', snippet: [], words: ['router'], score: 1 };
const key = (k: string, mod = false) => ({ key: k, metaKey: mod, ctrlKey: false, isComposing: false });

describe('matchPages', () => {
  it('uses the tree matcher: in-order letters, the whole run ranked first', () => {
    expect(matchPages(PAGES, 'router').map((p) => p.id)).toEqual(['b', 'a']);
    expect(matchPages(PAGES, 'ops').map((p) => p.id)).toEqual(['c']);
    expect(matchPages(PAGES, '')).toEqual([]);
  });
});

describe('searchRows', () => {
  it('lists pages, then content, and ALWAYS ends with Ask', () => {
    expect(searchRows(PAGES, [HIT], 'router').map((row) => row.kind)).toEqual(['page', 'page', 'content', 'ask']);
    expect(searchRows(PAGES, [], 'zzz').map((row) => row.kind)).toEqual(['ask']);
    expect(searchRows(PAGES, [HIT], ' ')).toEqual([]);
  });

  it('has no Ask row where the wiki has no chat', () => {
    expect(searchRows(PAGES, [HIT], 'router', false).map((row) => row.kind)).toEqual(['page', 'page', 'content']);
    expect(searchRows(PAGES, [], 'zzz', false)).toEqual([]);
  });
});

describe('searchKeyAction', () => {
  const rows = searchRows(PAGES, [HIT], 'router');

  it('moves with the arrows, wrapping', () => {
    expect(searchKeyAction(key('ArrowDown'), rows, 0)).toEqual({ type: 'move', index: 1 });
    expect(searchKeyAction(key('ArrowDown'), rows, 3)).toEqual({ type: 'move', index: 0 });
    expect(searchKeyAction(key('ArrowUp'), rows, 0)).toEqual({ type: 'move', index: 3 });
  });

  it('opens the active row on Enter, and asks on ⌘/Ctrl+Enter', () => {
    expect(searchKeyAction(key('Enter'), rows, 2)).toEqual({ type: 'open', row: rows[2] });
    expect(searchKeyAction(key('Enter', true), rows, 2)).toEqual({ type: 'ask' });
    expect(searchKeyAction({ key: 'Enter', metaKey: false, ctrlKey: true, isComposing: false }, rows, 0)).toEqual({ type: 'ask' });
  });

  it('leaves an Enter that commits an IME composition to the IME', () => {
    expect(searchKeyAction({ ...key('Enter'), isComposing: true }, rows, 2)).toBeNull();
    expect(searchKeyAction(key('Process'), rows, 2)).toBeNull();
  });

  it('does not ask without an Ask row', () => {
    expect(searchKeyAction(key('Enter', true), searchRows(PAGES, [HIT], 'router', false), 0)).toBeNull();
  });

  it('ignores other keys and an empty list', () => {
    expect(searchKeyAction(key('a'), rows, 0)).toBeNull();
    expect(searchKeyAction(key('Enter'), [], 0)).toBeNull();
  });
});
