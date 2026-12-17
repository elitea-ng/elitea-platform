import { describe, expect, it, vi } from 'vitest';

import { claimShortcut, claimedShortcut } from './shortcutClaims';

describe('shortcutClaims', () => {
  it('holds a claim until it is released, newest first', () => {
    expect(claimedShortcut('mod+k')).toBeUndefined();
    const outer = vi.fn();
    const inner = vi.fn();
    const releaseOuter = claimShortcut('mod+k', outer);
    const releaseInner = claimShortcut('mod+k', inner);
    expect(claimedShortcut('mod+k')).toBe(inner);
    releaseInner();
    expect(claimedShortcut('mod+k')).toBe(outer);
    releaseInner();
    expect(claimedShortcut('mod+k')).toBe(outer);
    releaseOuter();
    expect(claimedShortcut('mod+k')).toBeUndefined();
  });
});
