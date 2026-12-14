import { describe, expect, it } from 'vitest';

import { formatCodePackageLock, parseCodePackageLock } from './codePackageLock.helpers';

describe('Code node package lock (#3493)', () => {
  it('parses one package and integrity per line and round-trips', () => {
    const text = 'is-number@7.0.0 sha512-abc\nhttps://jsr.io/@std/path/1.0.8/mod.ts deadbeef\n';
    const lock = parseCodePackageLock(text);
    expect(lock).toEqual({
      'is-number@7.0.0': 'sha512-abc',
      'https://jsr.io/@std/path/1.0.8/mod.ts': 'deadbeef',
    });
    expect(parseCodePackageLock(formatCodePackageLock(lock))).toEqual(lock);
  });

  it('clears on empty text', () => {
    expect(parseCodePackageLock('  \n ')).toBeUndefined();
    expect(formatCodePackageLock(undefined)).toBe('');
  });

  it.each([
    'left-pad sha512-abc',
    'left-pad@1.0.0',
    'left-pad@1.0.0 sha512 extra',
    'a@1 x\na@1 y',
    `a@1 ${'x'.repeat(257)}`,
  ])('refuses %j', text => {
    expect(parseCodePackageLock(text)).toBeNull();
  });
});
