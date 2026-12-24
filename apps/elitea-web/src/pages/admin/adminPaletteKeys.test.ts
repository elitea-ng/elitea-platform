import { describe, expect, it } from 'vitest';

import { isSlashOpen, isTypingTarget } from './adminPaletteKeys';

describe('the keys outside the palette', () => {
  it('opens from outside a field on a bare slash only', () => {
    expect(isSlashOpen({ key: '/', metaKey: false, ctrlKey: false, altKey: false })).toBe(true);
    expect(isSlashOpen({ key: '/', metaKey: true, ctrlKey: false, altKey: false })).toBe(false);
    expect(isSlashOpen({ key: 'k', metaKey: false, ctrlKey: false, altKey: false })).toBe(false);
  });

  it('knows where the user types', () => {
    expect(isTypingTarget(document.createElement('input'))).toBe(true);
    expect(isTypingTarget(document.createElement('textarea'))).toBe(true);
    expect(isTypingTarget(document.createElement('select'))).toBe(true);
    expect(isTypingTarget(document.createElement('button'))).toBe(false);
    expect(isTypingTarget(null)).toBe(false);
  });
});
