import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { normalizeScope } from '../agent-builder/index';
import { supportContactLink } from '../support/index';
import { cleanHeading } from '../wiki/wikiCitations';
import { parseRepositoryIdentity } from '../wiki/repoUrl';
import { trimChars, trimEndChars } from './trimChars';

describe('trimChars', () => {
  it('removes the listed characters from the ends only', () => {
    assert.equal(trimChars('//a/b//', '/'), 'a/b');
    assert.equal(trimChars('a/b', '/'), 'a/b');
    assert.equal(trimChars('///', '/'), '');
    assert.equal(trimChars('', '/'), '');
    assert.equal(trimEndChars('//a/b//', '/'), '//a/b');
    assert.equal(trimEndChars('ends."', '.,"'), 'ends');
  });
});

describe('text helpers on a long run of one character', () => {
  const RUN = 150_000;
  // Quadratic time needs many seconds for this length; linear time, some milliseconds.
  const cases: Record<string, () => unknown> = {
    parseRepositoryIdentity: () => parseRepositoryIdentity(`git@host:a${'/'.repeat(RUN)}b`),
    normalizeScope: () => normalizeScope(`a${'/'.repeat(RUN)}b`),
    supportContactLink: () => supportContactLink('a'.repeat(RUN)),
    cleanHeading: () => cleanHeading('['.repeat(RUN)),
    'cleanHeading, open links': () => cleanHeading('[]('.repeat(RUN)),
  };
  for (const [name, run] of Object.entries(cases)) {
    it(`${name} answers in linear time`, () => {
      const start = performance.now();
      run();
      assert.ok(performance.now() - start < 3000);
    });
  }
});
