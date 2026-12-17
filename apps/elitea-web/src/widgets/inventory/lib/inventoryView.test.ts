/**
 * The workspace's view in the URL (#3971, #3972), and the tab it opens on.
 *
 * A reload or a shared link must land on the same view, and a stale or
 * hand-edited link must open the workspace rather than an error — so every
 * value is parsed, and an unknown one falls back to its default. A filter
 * change returns to page 1: page 7 of a new filter is usually empty.
 *
 * The workspace opens on Graph when the graph holds entities, on Sources when
 * it holds none (the owner's decision), and a `tab` in the URL wins over both.
 * Against the old workspace these fail: it always opened on Sources, and
 * kept none of its view in the URL.
 */
import { describe, expect, it } from 'vitest';

import { filterPatch, openingTab, pagingPatch, parseView } from './inventoryView';

describe('parseView', () => {
  it('reads every key of a shared link', () => {
    const view = parseView({
      tab: 'entities',
      q: 'checkout',
      type: 'class',
      layer: 'code',
      source: 'repo',
      sort: 'degree',
      page: '3',
      size: '100',
      entity: 'code:a',
      seed: 'code:b',
      depth: '2',
      limit: '2000',
    });
    expect(view).toEqual({
      tab: 'entities',
      filter: { query: 'checkout', entityType: 'class', layer: 'code', sourceToolkit: 'repo', sort: 'degree' },
      paging: { page: 3, size: 100 },
      entity: 'code:a',
      seed: 'code:b',
      depth: 2,
      limit: 2000,
    });
  });

  it('falls back to the default for anything it does not know', () => {
    const view = parseView({ tab: 'nope', sort: 'random', page: '-4', size: '7', depth: '9', limit: '3' });
    expect(view.tab).toBeNull();
    expect(view.filter.sort).toBe('');
    expect(view.paging).toEqual({ page: 1, size: 25 });
    expect(view.depth).toBe(1);
    expect(view.limit).toBe(500);
  });
});

describe('patches', () => {
  it('writes a filter with the page back to 1', () => {
    expect(
      filterPatch({ query: 'q', entityType: '', layer: 'code', sourceToolkit: '', sort: 'name' }),
    ).toEqual({ q: 'q', type: '', layer: 'code', source: '', sort: 'name', page: '' });
  });

  it('keeps page 1 and the default size out of the URL', () => {
    expect(pagingPatch({ page: 1, size: 25 })).toEqual({ page: '', size: '' });
    expect(pagingPatch({ page: 4, size: 50 })).toEqual({ page: '4', size: '50' });
  });
});

describe('openingTab', () => {
  const none = parseView({});

  it('opens on Graph when the graph holds entities', () => {
    expect(openingTab(none, { nodeCount: 6, isPending: false, isError: false })).toBe('graph');
  });

  it('opens on Sources when the graph is empty or cannot be read', () => {
    expect(openingTab(none, { nodeCount: 0, isPending: false, isError: false })).toBe('sources');
    expect(openingTab(none, { nodeCount: null, isPending: false, isError: false })).toBe('sources');
    expect(openingTab(none, { nodeCount: null, isPending: false, isError: true })).toBe('sources');
  });

  it('decides nothing while the count is being read', () => {
    expect(openingTab(none, { nodeCount: null, isPending: true, isError: false })).toBeNull();
  });

  it('lets the URL tab win', () => {
    expect(openingTab(parseView({ tab: 'stats' }), { nodeCount: 6, isPending: false, isError: false })).toBe('stats');
  });
});
