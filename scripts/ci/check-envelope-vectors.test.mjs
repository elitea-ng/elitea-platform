// node --test scripts/ci/check-envelope-vectors.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

import { check, CONFORMANCE_LOCK, conformanceLockAt, conformanceLockFor, LOCK, lockAt, lockFor, VECTORS } from './check-envelope-vectors.mjs';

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

const run = (root, base) => check(root, { baseLockText: lockAt(root, base), baseConformanceText: conformanceLockAt(root, base) });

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

/** A conformance file next to the vectors, and the lock re-written for the directory. */
function writeConformance(root, name, text, { relock = true } = {}) {
  fs.writeFileSync(path.join(root, path.dirname(VECTORS), name), text);
  if (relock) fs.writeFileSync(path.join(root, CONFORMANCE_LOCK), `${JSON.stringify(conformanceLockFor(root), null, 2)}\n`);
}

test('locked conformance files pass without a grammar version bump', () => {
  const { root, base } = repo();
  writeConformance(root, 'untrusted_neutralize_vectors.json', '{"cases":[]}\n');
  writeConformance(root, 'deepwiki_ask_golden.json', '{"messages":[]}\n');
  assert.deepEqual(run(root, base), []);
});

test('a mutated conformance file fails until it is re-locked', () => {
  const { root, base } = repo();
  writeConformance(root, 'untrusted_neutralize_vectors.json', '{"cases":[]}\n');
  writeConformance(root, 'untrusted_neutralize_vectors.json', '{"cases":[1]}\n', { relock: false });
  assert.match(run(root, base).join('\n'), /untrusted_neutralize_vectors\.json differs from/);
  writeConformance(root, 'deepwiki_ask_golden.json', '{"messages":[]}\n', { relock: false });
  assert.match(check(root).join('\n'), /deepwiki_ask_golden\.json is not in/);
});

test('a conformance file without a lock, or a locked file that is gone, fails', () => {
  const { root } = repo();
  writeConformance(root, 'untrusted_neutralize_vectors.json', '{}\n', { relock: false });
  assert.match(check(root).join('\n'), /untrusted_conformance\.lock\.json is missing/);
  writeConformance(root, 'untrusted_neutralize_vectors.json', '{}\n');
  fs.rmSync(path.join(root, path.dirname(VECTORS), 'untrusted_neutralize_vectors.json'));
  assert.match(check(root).join('\n'), /locks untrusted_neutralize_vectors\.json, which is missing/);
});

test('other fixtures in the directory are not conformance files', () => {
  const { root } = repo();
  fs.writeFileSync(path.join(root, path.dirname(VECTORS), 'memory_conformance.json'), '{}\n');
  assert.deepEqual(check(root), []);
});

/** A fixture repository whose base also locks the two conformance files. */
function conformanceRepo() {
  const { root } = repo();
  writeConformance(root, 'untrusted_neutralize_vectors.json', '{"cases":[]}\n');
  writeConformance(root, 'deepwiki_ask_golden.json', '{"messages":[]}\n');
  git(root, 'add', '.');
  git(root, 'commit', '-q', '-m', 'conformance');
  return { root, base: git(root, 'rev-parse', 'HEAD').trim() };
}

test('a re-locked golden request may change against the base', () => {
  const { root, base } = conformanceRepo();
  writeConformance(root, 'deepwiki_ask_golden.json', '{"messages":[1]}\n');
  assert.deepEqual(run(root, base), []);
});

test('re-locked neutraliser vectors fail against the base without a grammar bump, and pass with one', () => {
  const { root, base } = conformanceRepo();
  writeConformance(root, 'untrusted_neutralize_vectors.json', '{"cases":[1]}\n');
  assert.match(run(root, base).join('\n'), /untrusted_neutralize_vectors\.json changed against the base without a grammar version bump/);
  write(root, vectors(2, '<untrusted source="t">\nx\n</untrusted>'));
  assert.deepEqual(run(root, base), []);
});

test('dropping a locked conformance file, or the lock, fails against the base', () => {
  const { root, base } = conformanceRepo();
  fs.rmSync(path.join(root, path.dirname(VECTORS), 'deepwiki_ask_golden.json'));
  writeConformance(root, 'untrusted_neutralize_vectors.json', '{"cases":[]}\n');
  assert.match(run(root, base).join('\n'), /deepwiki_ask_golden\.json was locked at the base and is gone/);
  fs.rmSync(path.join(root, path.dirname(VECTORS), 'untrusted_neutralize_vectors.json'));
  fs.rmSync(path.join(root, CONFORMANCE_LOCK));
  assert.match(run(root, base).join('\n'), /untrusted_conformance\.lock\.json was removed against the base/);
});
