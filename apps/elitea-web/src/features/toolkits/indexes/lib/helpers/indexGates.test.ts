import { describe, expect, it } from 'vitest';

import { computeDisableRunTabReason } from '../../ui/IndexDetails/IndexDetails.helpers';
import { hasRetainedIndexData, indexBuildBlockedReason, indexSearchBlockedReason } from './indexGates';

const SEARCH = ['index_data', 'search_index'];

describe('indexSearchBlockedReason (issue 3562)', () => {
  it.each(['failed', 'cancelled', 'in_progress'])('keeps a %s reindex over retained data searchable', (state) => {
    expect(indexSearchBlockedReason({ state, indexed_chunks: 6 }, SEARCH)).toBeNull();
  });

  it('the Run tab is available after a failed reindex of an index that had data', () => {
    // The row the server sends after the reproduction's failed reindex: state failed, the index's totals kept.
    const index = { id: 'i1', metadata: { collection: 'docs', state: 'failed', indexed: 2, indexed_chunks: 6 } };
    expect(computeDisableRunTabReason(index, SEARCH)).toBeNull();
  });

  it.each(['failed', 'cancelled', 'in_progress'])('does not claim retained data for a %s clean_index run, which may have emptied the index', (state) => {
    expect(indexSearchBlockedReason({ state, indexed_chunks: 6, index_configuration: { clean_index: true } }, SEARCH)).toBe(
      state === 'in_progress' ? 'Unavailable while indexing is in progress' : 'The index has no data to search yet',
    );
    expect(indexSearchBlockedReason({ state, indexed_chunks: 6, index_configuration: { clean_index: false } }, SEARCH)).toBeNull();
  });

  it('still blocks a first build that failed before storing anything', () => {
    expect(indexSearchBlockedReason({ state: 'failed', indexed_chunks: 0 }, SEARCH)).toBe('The index has no data to search yet');
    expect(indexSearchBlockedReason({ state: 'failed' }, SEARCH)).toBe('The index has no data to search yet');
  });

  it('keeps the in-progress reason for a first build with no data', () => {
    expect(indexSearchBlockedReason({ state: 'in_progress', indexed_chunks: 0 }, SEARCH)).toBe('Unavailable while indexing is in progress');
  });

  it('a completed or partly indexed index is searchable', () => {
    expect(indexSearchBlockedReason({ state: 'completed' }, SEARCH)).toBeNull();
    expect(indexSearchBlockedReason({ state: 'partly_indexed' }, SEARCH)).toBeNull();
  });

  it('needs a search tool in every state', () => {
    expect(indexSearchBlockedReason({ state: 'completed' }, ['index_data'])).toBe('No search tools are selected in the toolkit');
    expect(indexSearchBlockedReason({ state: 'failed', indexed_chunks: 6 }, ['index_data'])).toBe('No search tools are selected in the toolkit');
  });

  it('reads retained data from indexed_chunks only', () => {
    expect(hasRetainedIndexData({ indexed_chunks: 1 })).toBe(true);
    expect(hasRetainedIndexData({ indexed_chunks: '3' })).toBe(true);
    expect(hasRetainedIndexData({ indexed: 4 })).toBe(false);
    expect(hasRetainedIndexData(undefined)).toBe(false);
  });
});

describe('indexBuildBlockedReason (issue 3474)', () => {
  const blocked = 'Enable the “Index data” tool to activate indexing';

  it('blocks a build when the selection names other tools but not Index data', () => {
    expect(indexBuildBlockedReason({ settings: { selected_tools: ['search_index', 'get_issues'] } })).toBe(blocked);
  });

  it('allows a build when Index data is selected', () => {
    expect(indexBuildBlockedReason({ settings: { selected_tools: ['get_issues', 'index_data'] } })).toBeNull();
  });

  it('an empty or absent selection is unrestricted', () => {
    expect(indexBuildBlockedReason({ settings: { selected_tools: [] } })).toBeNull();
    expect(indexBuildBlockedReason({ settings: {} })).toBeNull();
    expect(indexBuildBlockedReason({})).toBeNull();
  });
});
