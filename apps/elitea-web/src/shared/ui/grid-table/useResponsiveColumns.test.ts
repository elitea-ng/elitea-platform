import { describe, expect, it } from 'vitest';

import { responsiveColumns, trackWithHeaderFloor } from './useResponsiveColumns';

describe('trackWithHeaderFloor', () => {
  it('keeps a column at least as wide as the longest word of its header', () => {
    expect(trackWithHeaderFloor('3rem', 'No.', false)).toBe('max(3rem, 4.05rem)');
    expect(trackWithHeaderFloor('minmax(4rem, 1fr)', 'Window', false)).toBe('minmax(max(4rem, 5.85rem), 1fr)');
    expect(trackWithHeaderFloor('1fr', 'Confidence', true)).toBe('minmax(9.75rem, 1fr)');
  });

  it('floors by the longest word, not the whole label', () => {
    expect(trackWithHeaderFloor('6rem', 'Project exceptions', false)).toBe('max(6rem, 8.25rem)');
    expect(trackWithHeaderFloor('6rem', 'A b c', false)).toBe('max(6rem, 2.85rem)');
  });

  it('leaves a track it cannot read and an empty header as they are', () => {
    expect(trackWithHeaderFloor('12ch', 'Name', false)).toBe('12ch');
    expect(trackWithHeaderFloor('8rem', '', false)).toBe('8rem');
  });

  it('is what the table template carries', () => {
    const columns = [{ field: 'a', label: 'Window', width: '4rem', render: () => '' }];
    expect(responsiveColumns(columns, 1000, false).gridTemplateColumns).toBe('max(4rem, 5.85rem)');
  });
});
