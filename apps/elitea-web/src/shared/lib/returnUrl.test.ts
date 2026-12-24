import { describe, expect, it } from 'vitest';

import { safeReturnHref, withNewSkillId, withNewToolkitId } from './returnUrl';

describe('safeReturnHref (issue 3480)', () => {
  it('keeps an in-app path with its query', () => {
    expect(safeReturnHref('/agents/all/00000005-0000-4000-8001-000000000000?view=x')).toBe('/agents/all/00000005-0000-4000-8001-000000000000?view=x');
  });

  it.each([
    ['another origin', 'https://example.com/agents/all/5'],
    ['a protocol-relative address', '//example.com/agents'],
    ['a backslash host', '/\\example.com'],
    ['a script scheme', 'javascript:alert(1)'],
    ['a relative path', 'agents/all/5'],
    ['an empty value', ''],
    ['a non-string', { a: 1 }],
  ])('refuses %s', (_label, raw) => {
    expect(safeReturnHref(raw)).toBeUndefined();
  });
});

describe('withNewSkillId', () => {
  it('adds the new skill id and keeps the other params', () => {
    expect(withNewSkillId('/agents/all/00000005-0000-4000-8001-000000000000?view=x', '00000042-0000-4000-8001-000000000000')).toBe('/agents/all/00000005-0000-4000-8001-000000000000?view=x&newSkillId=00000042-0000-4000-8001-000000000000');
  });
});

describe('withNewToolkitId (issue 3684)', () => {
  it('adds the new toolkit id and keeps the other params and the hash', () => {
    expect(withNewToolkitId('/agents/all/00000005-0000-4000-8001-000000000000?name=a&destTab=Configuration#tools', '00000007-0000-4000-8001-000000000000')).toBe('/agents/all/00000005-0000-4000-8001-000000000000?name=a&destTab=Configuration&newToolkitId=00000007-0000-4000-8001-000000000000#tools');
  });
});
