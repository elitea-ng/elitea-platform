// node --test scripts/ci/check-envelope-vectors.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

import { check, LOCK, lockAt, lockFor, VECTORS } from './check-envelope-vectors.mjs';

const vectors = (version, wire) => `${JSON.stringify({ grammar_version: version, written: [{ wire }], parsed: [] }, null, 2)}\n`;
const lockText = (raw) => `${JSON.stringify(lockFor(raw), null, 2)}\n`;

function git(root, ...args) {
  return execFileSync('git', args, { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
}

function write(root, raw, lock = lockText(raw)) {
  fs.mkdirSync(path.join(root, path.dirname(VECTORS)), { recursive: true });
  fs.writeFileSync(path.join(root, VECTORS), raw);
  fs.writeFileSync(path.join(root, LOCK), lock);
}

/** A fixture repository whose base commit holds grammar 1, and the base sha. */
function repo() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'envelope-vectors-'));
  git(root, 'init', '-q');
  git(root, 'config', 'user.email', 'ci@example.invalid');
  git(root, 'config', 'user.name', 'ci');
  write(root, vectors(1, '<untrusted source="t">\nx\n</untrusted>'));
  git(root, 'add', '.');
  git(root, 'commit', '-q', '-m', 'base');
  return { root, base: git(root, 'rev-parse', 'HEAD').trim() };
}

const run = (root, base) => check(root, { baseLockText: lockAt(root, base) });

test('unchanged vectors pass against the base', () => {
  const { root, base } = repo();
  assert.deepEqual(run(root, base), []);
});

test('changed vectors with the same grammar version fail', () => {
  const { root, base } = repo();
  write(root, vectors(1, '<untrusted source="t" provenance="tool">\nx\n</untrusted>'));
  assert.match(run(root, base).join('\n'), /without a grammar version bump/);
});

test('changed vectors with a bumped grammar version pass', () => {
  const { root, base } = repo();
  write(root, vectors(2, '<untrusted source="t" provenance="tool">\nx\n</untrusted>'));
  assert.deepEqual(run(root, base), []);
});

test('vectors that differ from the lock fail, with or without a base', () => {
  const { root, base } = repo();
  const stale = fs.readFileSync(path.join(root, LOCK), 'utf8');
  write(root, vectors(2, '<untrusted source="u">\nx\n</untrusted>'), stale);
  assert.match(run(root, base).join('\n'), /differs from/);
  assert.match(check(root).join('\n'), /differs from/);
});

test('a lock whose version is not the vectors\' version fails', () => {
  const { root } = repo();
  const raw = vectors(2, 'x');
  write(root, raw, `${JSON.stringify({ ...lockFor(raw), grammar_version: 3 })}\n`);
  assert.match(check(root).join('\n'), /names grammar_version 3, the vectors 2/);
});

test('a lower grammar version fails', () => {
  const { root } = repo();
  write(root, vectors(2, 'y'));
  git(root, 'commit', '-qam', 'v2');
  const base = git(root, 'rev-parse', 'HEAD').trim();
  write(root, vectors(1, 'z'));
  assert.match(run(root, base).join('\n'), /went down from 2 to 1/);
});

test('a base without the lock passes the bump check', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'envelope-vectors-'));
  git(root, 'init', '-q');
  git(root, 'config', 'user.email', 'ci@example.invalid');
  git(root, 'config', 'user.name', 'ci');
  fs.writeFileSync(path.join(root, 'README'), 'x');
  git(root, 'add', '.');
  git(root, 'commit', '-q', '-m', 'before the vectors');
  const base = git(root, 'rev-parse', 'HEAD').trim();
  write(root, vectors(1, 'x'));
  assert.equal(lockAt(root, base), null);
  assert.deepEqual(run(root, base), []);
});

test('an unknown base revision is an error, not a pass', () => {
  const { root } = repo();
  assert.throws(() => lockAt(root, '0123456789abcdef0123456789abcdef01234567'));
});

test('the repository\'s own vectors match their lock', () => {
  const here = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  assert.deepEqual(check(here), []);
});
