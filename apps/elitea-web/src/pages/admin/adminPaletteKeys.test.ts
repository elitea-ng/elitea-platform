import { describe, expect, it } from 'vitest';

import { isSlashOpen, isTypingTarget, paletteKeyAction, type PaletteKey } from './adminPaletteKeys';

function key(name: string, extra: Partial<PaletteKey> = {}): PaletteKey {
  return { key: name, metaKey: false, ctrlKey: false, shiftKey: false, isComposing: false, ...extra };
}

// Three groups of 2, 3 and 1 rows.
const STARTS = [0, 2, 5];

describe('the palette keyboard', () => {
  it('moves with the arrows and wraps at both ends', () => {
    expect(paletteKeyAction(key('ArrowDown'), 6, 0, STARTS)).toEqual({ type: 'move', index: 1 });
    expect(paletteKeyAction(key('ArrowDown'), 6, 5, STARTS)).toEqual({ type: 'move', index: 0 });
    expect(paletteKeyAction(key('ArrowUp'), 6, 0, STARTS)).toEqual({ type: 'move', index: 5 });
  });

  it('opens the highlighted row on Enter, in a new tab with Cmd or Ctrl', () => {
    expect(paletteKeyAction(key('Enter'), 6, 3, STARTS)).toEqual({ type: 'open', index: 3, newTab: false });
    expect(paletteKeyAction(key('Enter', { metaKey: true }), 6, 3, STARTS)).toEqual({ type: 'open', index: 3, newTab: true });
    expect(paletteKeyAction(key('Enter', { ctrlKey: true }), 6, 3, STARTS)).toEqual({ type: 'open', index: 3, newTab: true });
  });

  it('cycles groups with Tab and Shift+Tab', () => {
    expect(paletteKeyAction(key('Tab'), 6, 0, STARTS)).toEqual({ type: 'move', index: 2 });
    expect(paletteKeyAction(key('Tab'), 6, 3, STARTS)).toEqual({ type: 'move', index: 5 });
    expect(paletteKeyAction(key('Tab'), 6, 5, STARTS)).toEqual({ type: 'move', index: 0 });
    expect(paletteKeyAction(key('Tab', { shiftKey: true }), 6, 2, STARTS)).toEqual({ type: 'move', index: 0 });
    expect(paletteKeyAction(key('Tab', { shiftKey: true }), 6, 0, STARTS)).toEqual({ type: 'move', index: 5 });
    // With one group Tab is left to the browser.
    expect(paletteKeyAction(key('Tab'), 6, 0, [0])).toBeNull();
  });

  it('does nothing without rows, while an IME composes, or for another key', () => {
    expect(paletteKeyAction(key('ArrowDown'), 0, 0, [])).toBeNull();
    expect(paletteKeyAction(key('Enter', { isComposing: true }), 6, 0, STARTS)).toBeNull();
    expect(paletteKeyAction(key('Process'), 6, 0, STARTS)).toBeNull();
    expect(paletteKeyAction(key('a'), 6, 0, STARTS)).toBeNull();
  });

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
