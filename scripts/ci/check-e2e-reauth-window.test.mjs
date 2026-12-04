// node --test scripts/ci/check-e2e-reauth-window.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { check, findings } from './check-e2e-reauth-window.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const V = 'ELITEA_SESSION_REAUTHENTICATION_MAX_AGE';

test('the default, by literal, empty or as a pass-through default, passes anywhere', () => {
  const files = [
    { file: 'deploy/helm/elitea/values.yaml', text: `    ${V}: ""\n` },
    { file: 'deploy/docker-compose.yml', text: `      ${V}: "\${${V}:-15m}"\n` },
    { file: 'deploy/native/standalone-full.mjs', text: `          ${V}: d("${V}", "15m"),\n` },
    { file: 'deploy/x.yml', text: `  ${V}: 15m\n# ${V}: 24h in a comment\n` },
  ];
  assert.deepEqual(findings(files), []);
});

test('a longer window outside the E2E stacks fails, naming the line', () => {
  const problems = findings([
    { file: 'deploy/helm/elitea/values.yaml', text: `a: 1\n    ${V}: "24h"\n` },
    { file: 'deploy/docker-compose.yml', text: `      ${V}: "\${${V}:-24h}"\n` },
    { file: '.github/workflows/ci-go.yml', text: `env:\n  ${V}: 24h\n` },
  ]);
  assert.equal(problems.length, 3);
  assert.match(problems[0], /values\.yaml:2:/);
  assert.match(problems[2], /ci-go\.yml:2:/);
});

test('the E2E stacks may set their own window', () => {
  assert.deepEqual(
    findings([
      { file: 'deploy/docker-compose.e2e-standalone.yml', text: `      ${V}: "24h"\n` },
      { file: '.github/workflows/ci-web-e2e.yml', text: `  ${V}: 24h\n` },
    ]),
    [],
  );
});

test('this tree passes', () => {
  assert.deepEqual(check(REPO), []);
});
