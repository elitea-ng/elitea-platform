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

describe('searchRows with server hits (issue 3994 L3/L4)', () => {
  const symbol = { name: 'Router', kind: 'class', marker: '<code_source: r.go:L1-L2>', path: 'r.go', startLine: 1, endLine: 2, doc: '' };
  const section = (pageId: string, slug: string | null) => ({ pageId, slug, place: 'P', snippet: '' });

  it('puts server sections and symbols after the local rows and before Ask', () => {
    const rows = searchRows(PAGES, [HIT], 'router', true, { sections: [section('c', 'roll')], symbols: [symbol] });
    expect(rows.map((row) => row.kind)).toEqual(['page', 'page', 'content', 'server', 'symbol', 'ask']);
    expect(rows[3]).toMatchObject({ kind: 'server', pageTitle: 'Deploy' });
  });

  it('drops a section the local index already listed, a repeat, and one on a page not in the open version', () => {
    const sections = [section('a', 'x'), section('c', 'roll'), section('c', 'roll'), section('gone', null)];
    const rows = searchRows(PAGES, [HIT], 'zzz', false, { sections, symbols: [] });
    expect(rows.filter((row) => row.kind === 'server')).toHaveLength(1);
  });

  it('shows server rows when the local index found nothing', () => {
    expect(searchRows(PAGES, [], 'zzz', true, { sections: [], symbols: [symbol] }).map((row) => row.kind)).toEqual(['symbol', 'ask']);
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
