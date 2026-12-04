// node --test scripts/ci/check-break-glass-runbook.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { REQUIRED_ANCHORS, RUNBOOK, anchors, check, slug } from './check-break-glass-runbook.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const HEADINGS = [
  '## Quarterly drill',
  '### The database is down',
  '### Repair the environment first',
  '### Issue a credential at incident time',
  '### The level for an identity provider repair',
  '### The address inside the source range',
];
const runbook = (...headings) => `---\ntitle: x\n---\n\nText.\n\n${headings.join('\n\nBody.\n\n')}\n`;

test('a heading becomes the anchor Starlight gives it', () => {
  assert.equal(slug('The level for an identity provider repair'), 'the-level-for-an-identity-provider-repair');
  assert.equal(slug('Sign in with a sealed `credential`'), 'sign-in-with-a-sealed-credential');
  assert.equal(slug("What's checked, in order"), 'whats-checked-in-order');
  assert.deepEqual([...anchors('## Steps\n\n## Steps\n')], ['steps', 'steps-1']);
});

test('a heading inside a code fence is not an anchor', () => {
  assert.deepEqual([...anchors('```bash\n## Quarterly drill\n```\n')], []);
});

test('a runbook with every required section passes', () => {
  assert.deepEqual(check(runbook(...HEADINGS), []), []);
});

test('each missing section is named, by what it is for', () => {
  for (const [index, heading] of HEADINGS.entries()) {
    const problems = check(runbook(...HEADINGS.filter((_, i) => i !== index)), []);
    assert.equal(problems.length, 1, heading);
    assert.match(problems[0], new RegExp(Object.values(REQUIRED_ANCHORS)[index]));
  }
});

test('a renamed section fails, even when its words stay in the text', () => {
  const renamed = HEADINGS.map((h) => (h === '## Quarterly drill' ? '## Drill every quarter' : h));
  const problems = check(runbook(...renamed) + '\nThe quarterly drill is below.\n', []);
  assert.match(problems.join('\n'), /the quarterly drill \(#quarterly-drill\)/);
});

test('a link from another page to an anchor the runbook lacks fails', () => {
  const pages = [
    ['apps/elitea-docs/src/content/docs/deployment/hardening-checklist.mdx',
      'See [the drill](/deployment/break-glass-runbook#quarterly-drill) and [x](/deployment/break-glass-runbook#gone).'],
  ];
  const problems = check(runbook(...HEADINGS), pages);
  assert.deepEqual(problems, [
    'apps/elitea-docs/src/content/docs/deployment/hardening-checklist.mdx links to /deployment/break-glass-runbook#gone, which the runbook does not have',
  ]);
});

test('a link inside the runbook to its own missing anchor fails', () => {
  const source = runbook(...HEADINGS) + '\nSee [the drill](#quarterly-drill) and [nothing](#no-such-section).\n';
  const problems = check(source, [[RUNBOOK, source]]);
  assert.equal(problems.length, 1);
  assert.match(problems[0], /#no-such-section/);
});

test('the runbook in this tree passes', () => {
  const source = fs.readFileSync(path.join(REPO, RUNBOOK), 'utf8');
  assert.deepEqual(check(source, [[RUNBOOK, source]]), []);
});
