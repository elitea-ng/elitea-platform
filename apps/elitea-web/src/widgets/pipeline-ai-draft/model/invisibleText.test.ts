import { describe, expect, it } from 'vitest';

import { containsInvisible, markInvisible } from './invisibleText';

describe('markInvisible', () => {
  it('writes out zero-width, bidi and control characters, and keeps line breaks and tabs', () => {
    expect(markInvisible('a\u200Bb')).toBe('a⟦U+200B⟧b');
    expect(markInvisible('x\u202Ey\u2066z\u2069')).toBe('x⟦U+202E⟧y⟦U+2066⟧z⟦U+2069⟧');
    expect(markInvisible('a\u0000b\rc\uFEFF')).toBe('a⟦U+0000⟧b⟦U+000D⟧c⟦U+FEFF⟧');
    expect(markInvisible('a\n\tb')).toBe('a\n\tb');
  });

  it('leaves the letters of right-to-left languages as they are', () => {
    const text = 'مرحبا بالعالم שלום עולם سلام';
    expect(markInvisible(text)).toBe(text);
  });
});

describe('containsInvisible', () => {
  it('looks through nested values', () => {
    expect(containsInvisible({ a: [{ b: 'x\u200Dy' }] })).toBe(true);
    expect(containsInvisible({ a: [{ b: 'plain' }], n: 3, u: undefined })).toBe(false);
  });
});
