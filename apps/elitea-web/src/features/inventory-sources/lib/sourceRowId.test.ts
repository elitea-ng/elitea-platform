import { describe, expect, it } from 'vitest';

import { sourceRowId } from './sourceRowId';

describe('sourceRowId', () => {
  it('sends a stored id of digits as the number the facade reads', () => {
    expect(sourceRowId('9010')).toBe(9010);
    expect(sourceRowId('1')).toBe(1);
  });

  it('leaves anything else for the facade to refuse by name', () => {
    expect(sourceRowId('')).toBe('');
    expect(sourceRowId('abc')).toBe('abc');
    expect(sourceRowId(' 12')).toBe(' 12');
    expect(sourceRowId('-3')).toBe('-3');
    expect(sourceRowId('1e3')).toBe('1e3');
    expect(sourceRowId('9007199254740993')).toBe('9007199254740993');
  });
});
