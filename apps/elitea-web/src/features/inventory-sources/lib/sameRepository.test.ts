import { describe, expect, it } from 'vitest';

import { sameRepositorySources } from './sameRepository';

const toolkits = new Map([
  ['1', { name: 'shop-main', repository: 'org/shop', branch: 'main' }],
  ['2', { name: 'shop-dev', repository: 'org/shop', branch: 'main' }],
  ['3', { name: 'billing', repository: 'org/billing', branch: 'main' }],
]);

describe('sameRepositorySources (issue 3924)', () => {
  it('names the configured sources on the same repository and branch', () => {
    const candidate = { name: 'shop-again', repository: 'org/shop', branch: 'main' };
    expect(sameRepositorySources(candidate, ['1', '3'], toolkits, {})).toEqual(['shop-main']);
  });

  it("reads a configured source's branch from its scope first", () => {
    const candidate = { name: 'shop-again', repository: 'org/shop', branch: 'main' };
    const settings = { source_configs: { '1': { branch: 'release' } } };
    expect(sameRepositorySources(candidate, ['1', '2'], toolkits, settings)).toEqual(['shop-dev']);
    expect(
      sameRepositorySources({ ...candidate, branch: 'release' }, ['1', '2'], toolkits, settings),
    ).toEqual(['shop-main']);
  });

  it('warns about nothing for a toolkit that names no repository', () => {
    expect(sameRepositorySources({ name: 'x', repository: '', branch: 'main' }, ['1'], toolkits, {})).toEqual([]);
  });
});
