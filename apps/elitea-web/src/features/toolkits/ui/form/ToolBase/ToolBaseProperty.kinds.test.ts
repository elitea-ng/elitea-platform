import { describe, expect, it } from 'vitest';

import { resolveFieldKind } from './ToolBaseProperty.kinds';

// The served schema of a toolkit that has targets says `allowed_targets` is
// `array | null` (ADR-0044 amendment 2). It must get the list input: as a plain
// text field it would save a string, and the server refuses a string.
describe('resolveFieldKind of the allowed targets', () => {
  const optionalList = { anyOf: [{ type: 'array', items: { type: 'string' } }, { type: 'null' }], title: 'Allowed Targets' };

  it('gives allowed_targets the list input', () => {
    expect(resolveFieldKind({ key: 'allowed_targets', schema: optionalList, isSecret: false })).toBe('array');
  });

  it('keeps scopes on the list input and an unrelated optional list on the plain field', () => {
    expect(resolveFieldKind({ key: 'scopes', schema: optionalList, isSecret: false })).toBe('array');
    expect(resolveFieldKind({ key: 'labels', schema: optionalList, isSecret: false })).toBe('default');
  });
});
