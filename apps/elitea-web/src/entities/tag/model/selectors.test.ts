import { shortId } from '@/shared/ui/IdText';
import { describe, expect, it } from 'vitest';

import { dedupeTagsById, dedupeTagsByName, filterTagsByQuery, sortTagsByName, tagLabel } from './selectors';
import type { Tag } from './types';

const tag = (id: string, name: string): Tag => ({ id, name, data: null });

describe('sortTagsByName', () => {
  it('sorts case-insensitively', () => {
    const tags = [tag('00000001-0000-4000-8001-000000000000', 'zebra'), tag('00000002-0000-4000-8001-000000000000', 'Apple'), tag('00000003-0000-4000-8001-000000000000', 'banana')];
    expect(sortTagsByName(tags).map((t) => t.name)).toEqual(['Apple', 'banana', 'zebra']);
  });

  it('does not mutate the input array', () => {
    const tags = [tag('00000001-0000-4000-8001-000000000000', 'b'), tag('00000002-0000-4000-8001-000000000000', 'a')];
    const copy = [...tags];
    sortTagsByName(tags);
    expect(tags).toEqual(copy);
  });

  it('handles an empty list', () => {
    expect(sortTagsByName([])).toEqual([]);
  });
});

describe('dedupeTagsById', () => {
  it('keeps the first occurrence of each id', () => {
    const tags = [tag('00000001-0000-4000-8001-000000000000', 'first'), tag('00000002-0000-4000-8001-000000000000', 'other'), tag('00000001-0000-4000-8001-000000000000', 'duplicate')];
    expect(dedupeTagsById(tags)).toEqual([tag('00000001-0000-4000-8001-000000000000', 'first'), tag('00000002-0000-4000-8001-000000000000', 'other')]);
  });

  it('is a no-op when every id is unique', () => {
    const tags = [tag('00000001-0000-4000-8001-000000000000', 'a'), tag('00000002-0000-4000-8001-000000000000', 'b')];
    expect(dedupeTagsById(tags)).toEqual(tags);
  });
});

describe('dedupeTagsByName', () => {
  it('keeps the first occurrence of each name, distinct from id-based dedupe', () => {
    const tags = [tag('00000001-0000-4000-8001-000000000000', 'shared'), tag('00000002-0000-4000-8001-000000000000', 'shared'), tag('00000003-0000-4000-8001-000000000000', 'unique')];
    expect(dedupeTagsByName(tags)).toEqual([tag('00000001-0000-4000-8001-000000000000', 'shared'), tag('00000003-0000-4000-8001-000000000000', 'unique')]);
  });
});

describe('filterTagsByQuery', () => {
  const tags = [tag('00000001-0000-4000-8001-000000000000', 'Python'), tag('00000002-0000-4000-8001-000000000000', 'python-lib'), tag('00000003-0000-4000-8001-000000000000', 'Go')];

  it('matches case-insensitive substrings', () => {
    expect(filterTagsByQuery(tags, 'PY').map((t) => t.id)).toEqual(['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000']);
  });

  it('returns every tag for a blank query', () => {
    expect(filterTagsByQuery(tags, '   ')).toEqual(tags);
  });

  it('returns an empty array when nothing matches', () => {
    expect(filterTagsByQuery(tags, 'rust')).toEqual([]);
  });
});

describe('tagLabel', () => {
  it('returns the name when non-blank', () => {
    expect(tagLabel(tag('00000001-0000-4000-8001-000000000000', 'ml'))).toBe('ml');
  });

  it('falls back to #id when the name is blank', () => {
    expect(tagLabel(tag('00000007-0000-4000-8001-000000000000', '   '))).toBe(`#${shortId('00000007-0000-4000-8001-000000000000')}`);
  });
});
