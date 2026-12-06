#!/usr/bin/env node
// The untrusted-content envelope vectors change only with a grammar version
// bump (ADR-0058 decision 3, E1.15 #2563).
//
// The worker's writer (libs/rust/agent-runtime/src/untrusted.rs) and the LLM
// gateway's parser (services/elitea-llm-gateway/internal/guardrail/envelope.go)
// both run one vector file. A change to it is a change to the grammar the two
// sides speak, and an older gateway keeps reading the older grammar, so the
// change must say so with a higher grammar_version. The lock file next to the
// vectors holds that version and the vectors' SHA-256. This guard fails when:
//
// * the vectors differ from the lock (sha256 or grammar_version), or the
//   lock's version is not the vectors' version;
// * with --base <rev> (a pull request's base commit), the lock changed against
//   the base without a higher grammar_version.
//
// A base without the lock (the commit that adds it) passes the second check.
//
// The other conformance files in the same directory (the neutraliser vectors
// `untrusted_*_vectors.json` of E1.16 #2564 and the `*_golden.json` requests
// such as the DeepWiki ask of E1.7b #2648) add coverage of the same grammar
// without changing it, so they change without a grammar version. They must
// not drift unseen either: CONFORMANCE_LOCK holds each one's SHA-256, the Rust
// and Go tests that read them check it, and this guard fails when a file is
// missing from the lock, a locked file is missing, or a hash differs.
// Against the base (--base), the shared contract cannot move quietly either:
// a file the base locked cannot be dropped (nor the lock itself), and a
// neutraliser vector file (`untrusted_*_vectors.json`, the escaping rule of
// the grammar) cannot change without a higher grammar_version. A golden
// request (`*_golden.json`) follows its engine's prompts, so it may change
// with a re-lock; the engine's and the gateway's tests both pin it.
//
//   node scripts/ci/check-envelope-vectors.mjs [--base <rev>] [repo-root]
//   node scripts/ci/check-envelope-vectors.mjs --write [repo-root]   (rewrite the lock)

import { createHash } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const VECTORS = 'libs/rust/agent-runtime/tests/fixtures/untrusted_envelope_vectors.json';
export const LOCK = 'libs/rust/agent-runtime/tests/fixtures/untrusted_envelope_vectors.lock.json';
export const CONFORMANCE_LOCK = 'libs/rust/agent-runtime/tests/fixtures/untrusted_conformance.lock.json';

const sha256 = (raw) => createHash('sha256').update(raw).digest('hex');

/** The conformance files (besides the grammar vectors) in the vectors' directory, sorted. */
export function conformanceFiles(root) {
  const dir = path.join(root, path.dirname(VECTORS));
  if (!fs.existsSync(dir)) return [];
  return fs
    .readdirSync(dir)
    .filter((name) => name !== path.basename(VECTORS) && (/^untrusted_.+_vectors\.json$/.test(name) || /_golden\.json$/.test(name)))
    .sort();
}

/** The conformance lock for the files in `root`. */
export function conformanceLockFor(root) {
  const dir = path.join(root, path.dirname(VECTORS));
  const files = {};
  for (const name of conformanceFiles(root)) files[name] = sha256(fs.readFileSync(path.join(dir, name)));
  return { files };
}

/** The problems with the conformance files against CONFORMANCE_LOCK. */
export function checkConformance(root) {
  const names = conformanceFiles(root);
  const lockPath = path.join(root, CONFORMANCE_LOCK);
  if (!fs.existsSync(lockPath)) {
    return names.length ? [`${CONFORMANCE_LOCK} is missing for ${names.join(', ')}: run node scripts/ci/check-envelope-vectors.mjs --write`] : [];
  }
  const lock = JSON.parse(fs.readFileSync(lockPath, 'utf8'));
  if (!lock || typeof lock.files !== 'object' || lock.files === null || Array.isArray(lock.files)) {
    return [`${CONFORMANCE_LOCK}: needs an object "files" of file name to sha256`];
  }
  const want = conformanceLockFor(root).files;
  const problems = [];
  for (const name of Object.keys(lock.files).sort()) {
    if (!(name in want)) problems.push(`${CONFORMANCE_LOCK} locks ${name}, which is missing`);
  }
  for (const [name, hash] of Object.entries(want)) {
    if (!(name in lock.files)) problems.push(`${name} is not in ${CONFORMANCE_LOCK}: run node scripts/ci/check-envelope-vectors.mjs --write`);
    else if (lock.files[name] !== hash) problems.push(`${name} differs from ${CONFORMANCE_LOCK}: a deliberate change re-locks it with node scripts/ci/check-envelope-vectors.mjs --write`);
  }
  return problems;
}

/**
 * The problems with the conformance lock in `root` against the base's
 * (`baseText`, null: the base has none) when the grammar version stayed
 * `sameVersion`.
 */
export function checkConformanceBase(root, baseText, sameVersion) {
  if (baseText === null) return [];
  const base = JSON.parse(baseText).files ?? {};
  const lockPath = path.join(root, CONFORMANCE_LOCK);
  if (!fs.existsSync(lockPath)) return [`${CONFORMANCE_LOCK} was removed against the base: the shared conformance files are a contract of the worker, the engines and the gateway`];
  const head = JSON.parse(fs.readFileSync(lockPath, 'utf8')).files ?? {};
  const problems = [];
  for (const [name, hash] of Object.entries(base).sort()) {
    if (!(name in head)) problems.push(`${name} was locked at the base and is gone: dropping a shared conformance file weakens the contract both sides run`);
    else if (sameVersion && /^untrusted_.+_vectors\.json$/.test(name) && head[name] !== hash) {
      problems.push(`${name} changed against the base without a grammar version bump: the neutraliser vectors are the grammar's escaping rule`);
    }
  }
  return problems;
}

/** The lock for vector file bytes `raw`. */
export function lockFor(raw) {
  const vectors = JSON.parse(raw);
  return { grammar_version: vectors.grammar_version, sha256: sha256(raw) };
}

function parseLock(text, where) {
  const lock = JSON.parse(text);
  if (!Number.isInteger(lock.grammar_version) || typeof lock.sha256 !== 'string') {
    throw new Error(`${where}: the lock needs an integer grammar_version and a sha256`);
  }
  return lock;
}

/** The problems with the vectors and the lock in `root`, against `baseLockText` (null: no base lock). */
export function check(root, { baseLockText = null, baseConformanceText = null } = {}) {
  const problems = [];
  const raw = fs.readFileSync(path.join(root, VECTORS));
  let vectors;
  try {
    vectors = JSON.parse(raw);
  } catch (err) {
    return [`${VECTORS}: not JSON (${err.message})`];
  }
  if (!Number.isInteger(vectors.grammar_version) || vectors.grammar_version < 1) {
    problems.push(`${VECTORS}: grammar_version must be a positive integer`);
  }
  problems.push(...checkConformance(root));
  const lockPath = path.join(root, LOCK);
  if (!fs.existsSync(lockPath)) return [...problems, `${LOCK} is missing: run node scripts/ci/check-envelope-vectors.mjs --write`];
  const lock = parseLock(fs.readFileSync(lockPath, 'utf8'), LOCK);
  const want = lockFor(raw);
  if (lock.sha256 !== want.sha256) {
    problems.push(`${VECTORS} differs from ${LOCK}: raise grammar_version in the vectors (a grammar change) and run node scripts/ci/check-envelope-vectors.mjs --write`);
  }
  if (lock.grammar_version !== vectors.grammar_version) {
    problems.push(`${LOCK} names grammar_version ${lock.grammar_version}, the vectors ${vectors.grammar_version}`);
  }
  if (baseLockText !== null) {
    const base = parseLock(baseLockText, `${LOCK} at the base`);
    if (lock.grammar_version < base.grammar_version) {
      problems.push(`grammar_version went down from ${base.grammar_version} to ${lock.grammar_version}`);
    } else if (lock.sha256 !== base.sha256 && lock.grammar_version === base.grammar_version) {
      problems.push(`the envelope vectors changed against the base without a grammar version bump (still ${lock.grammar_version}): a gateway that reads version ${base.grammar_version} would misread the new grammar`);
    }
    problems.push(...checkConformanceBase(root, baseConformanceText, lock.grammar_version === base.grammar_version));
  } else {
    problems.push(...checkConformanceBase(root, baseConformanceText, true));
  }
  return problems;
}

/** The lock's text at git revision `rev` in `root`; null when the revision has no lock. */
export function lockAt(root, rev) {
  execFileSync('git', ['rev-parse', '--verify', `${rev}^{commit}`], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  try {
    return execFileSync('git', ['show', `${rev}:${LOCK}`], { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  } catch {
    return null;
  }
}

/** The conformance lock's text at git revision `rev` in `root`; null when the revision has none. */
export function conformanceLockAt(root, rev) {
  try {
    return execFileSync('git', ['show', `${rev}:${CONFORMANCE_LOCK}`], { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  } catch {
    return null;
  }
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const args = process.argv.slice(2);
  let base = null;
  let write = false;
  const rest = [];
  for (let i = 0; i < args.length; i++) {
    if (args[i] === '--base') base = args[++i];
    else if (args[i] === '--write') write = true;
    else rest.push(args[i]);
  }
  const root = rest[0] ?? path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  if (write) {
    fs.writeFileSync(path.join(root, LOCK), `${JSON.stringify(lockFor(fs.readFileSync(path.join(root, VECTORS))), null, 2)}\n`);
    console.log(`wrote ${LOCK}`);
    if (conformanceFiles(root).length) {
      fs.writeFileSync(path.join(root, CONFORMANCE_LOCK), `${JSON.stringify(conformanceLockFor(root), null, 2)}\n`);
      console.log(`wrote ${CONFORMANCE_LOCK}`);
    }
    process.exit(0);
  }
  const problems = check(root, {
    baseLockText: base ? lockAt(root, base) : null,
    baseConformanceText: base ? conformanceLockAt(root, base) : null,
  });
  for (const p of problems) console.log(`::error::${p}`);
  if (problems.length) process.exit(1);
  console.log(`envelope vectors: match the lock${base ? ` and the base ${base}` : ' (no base given: the bump check needs --base)'}`);
}
