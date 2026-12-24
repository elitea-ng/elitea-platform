import { describe, expect, it } from 'vitest';

import { neighboursAt, placeItem } from './itemOrder';

const A = '00000001-0000-4000-8001-000000000000';
const B = '00000002-0000-4000-8001-000000000000';
const C = '00000003-0000-4000-8001-000000000000';
const D = '00000004-0000-4000-8001-000000000000';
const E = '00000005-0000-4000-8001-000000000000';
const MISSING = '00000009-0000-4000-8001-000000000000';

describe('neighboursAt', () => {
  const ids = [A, B, C, D];

  it('names the items either side of the landing index, moving down', () => {
    expect(neighboursAt(ids, A, 2)).toEqual({ above: C, below: D });
  });

  it('names the items either side of the landing index, moving up', () => {
    expect(neighboursAt(ids, D, 1)).toEqual({ above: A, below: B });
  });

  it('has a null neighbour at either end', () => {
    expect(neighboursAt(ids, C, 0)).toEqual({ above: null, below: A });
    expect(neighboursAt(ids, B, 3)).toEqual({ above: D, below: null });
  });

  it('is undefined for a no-op drop, an index outside the list, or an entity not displayed', () => {
    expect(neighboursAt(ids, B, 1)).toBeUndefined();
    expect(neighboursAt(ids, B, -1)).toBeUndefined();
    expect(neighboursAt(ids, B, 4)).toBeUndefined();
    expect(neighboursAt(ids, MISSING, 0)).toBeUndefined();
  });
});

describe('placeItem', () => {
  it('puts the entity right after the item above', () => {
    expect(placeItem([A, B, C, D], A, { above: C, below: D })).toEqual([B, C, A, D]);
  });

  it('puts the entity right before the item below when there is none above', () => {
    expect(placeItem([A, B, C, D], D, { above: null, below: A })).toEqual([D, A, B, C]);
  });

  it('keeps hidden items in place: the neighbours are what was displayed', () => {
    // E is in the folder but not on screen (a search hides it).
    expect(placeItem([A, E, B, C], C, { above: A, below: B })).toEqual([A, C, E, B]);
  });

  it('puts the entity at the top when neither neighbour is in the list', () => {
    expect(placeItem([A, B], B, { above: MISSING, below: MISSING })).toEqual([B, A]);
  });
});

describe('a list that holds an id in capitals', () => {
  it('finds a neighbour and the moved item whatever the letter case', () => {
    const upper = '0000000A-0000-4000-8009-00000000000F';
    const lower = upper.toLowerCase();
    expect(neighboursAt([A, upper, C], lower, 2)).toEqual({ above: C, below: null });
    expect(placeItem([A, upper, C], lower, { above: C, below: null })).toEqual([A, C, lower]);
  });
});
