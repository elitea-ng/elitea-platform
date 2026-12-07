/** The support reference of a desktop turn's failure (ADR-0058 E8.13b, issue 2450): plain identifiers only. */
import { describe, expect, it } from 'vitest';

import { turnSupportRef } from './turnError';

describe('turnSupportRef', () => {
  it('keeps a plain identifier, trimmed', () => {
    expect(turnSupportRef({ support_ref: 'sr-0123456789abcdef' })).toBe('sr-0123456789abcdef');
    expect(turnSupportRef({ support_ref: '  sr-1:a.b_c  ' })).toBe('sr-1:a.b_c');
  });

  it('has none when the host sent none (a local failure, an older host)', () => {
    expect(turnSupportRef({})).toBeUndefined();
    expect(turnSupportRef({ support_ref: '' })).toBeUndefined();
    expect(turnSupportRef({ support_ref: '   ' })).toBeUndefined();
  });

  it('drops markup, line breaks and values over 128 characters', () => {
    expect(turnSupportRef({ support_ref: '<b>call me</b>' })).toBeUndefined();
    expect(turnSupportRef({ support_ref: 'sr-1\nsr-2' })).toBeUndefined();
    expect(turnSupportRef({ support_ref: 'a'.repeat(128) })).toBe('a'.repeat(128));
    expect(turnSupportRef({ support_ref: 'a'.repeat(129) })).toBeUndefined();
  });
});
