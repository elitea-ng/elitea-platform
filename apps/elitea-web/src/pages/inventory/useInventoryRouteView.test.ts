/**
 * Writing a view change into the URL (#3971): a key patched to '' leaves the
 * link, so a default (page 1, no facet) does not linger as `?page=`; every
 * other key of the URL is kept.
 */
import { describe, expect, it } from 'vitest';

import { applySearchPatch } from './useInventoryRouteView';

describe('applySearchPatch', () => {
  it('sets, removes and keeps keys', () => {
    expect(
      applySearchPatch({ tab: 'entities', page: '4', other: 'kept' }, { page: '', type: 'class', size: undefined }),
    ).toEqual({ tab: 'entities', type: 'class', other: 'kept' });
  });
});
