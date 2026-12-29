import { describe, expect, it } from 'vitest';

import { booleanFieldChecked, enumFieldEditValue, enumFieldOptions, resolveFieldKind } from './ToolBaseProperty.kinds';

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

// "Default Search Provider" is `Optional[Literal[...]]`: the served schema lists the choices
// in the string branch of `anyOf`, beside a `null` branch.
describe('an optional choice', () => {
  const optionalChoice = { title: 'Default Search Provider', anyOf: [{ type: 'string', enum: ['tavily', 'brave'] }, { type: 'null' }], default: null };

  it('is a choice field', () => {
    expect(resolveFieldKind({ key: 'default_search_provider', schema: optionalChoice, isSecret: false })).toBe('enum');
  });

  it('offers the choices and a first row that leaves it out, which stores null', () => {
    expect(enumFieldOptions(optionalChoice, 'Platform default')).toEqual([
      { label: 'Platform default', value: '' },
      { label: 'tavily', value: 'tavily' },
      { label: 'brave', value: 'brave' },
    ]);
    expect(enumFieldEditValue(optionalChoice, '')).toBeNull();
    expect(enumFieldEditValue(optionalChoice, 'brave')).toBe('brave');
  });

  it('adds no empty row to a required choice', () => {
    expect(enumFieldOptions({ type: 'string', enum: ['a'] }, 'Platform default')).toEqual([{ label: 'a', value: 'a' }]);
    expect(enumFieldEditValue({ type: 'string', enum: ['a'] }, '')).toBe('');
  });
});

describe('booleanFieldChecked', () => {
  it('shows the schema default until a value is stored', () => {
    expect(booleanFieldChecked({ type: 'boolean', default: true }, undefined)).toBe(true);
    expect(booleanFieldChecked({ type: 'boolean', default: true }, null)).toBe(true);
    expect(booleanFieldChecked({ type: 'boolean' }, undefined)).toBe(false);
  });

  it('shows a stored value, so a box the person unticked stays off', () => {
    expect(booleanFieldChecked({ type: 'boolean', default: true }, false)).toBe(false);
    expect(booleanFieldChecked({ type: 'boolean' }, true)).toBe(true);
  });
});
