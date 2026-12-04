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

/** The lock for vector file bytes `raw`. */
export function lockFor(raw) {
  const vectors = JSON.parse(raw);
  return { grammar_version: vectors.grammar_version, sha256: createHash('sha256').update(raw).digest('hex') };
}

function parseLock(text, where) {
  const lock = JSON.parse(text);
  if (!Number.isInteger(lock.grammar_version) || typeof lock.sha256 !== 'string') {
    throw new Error(`${where}: the lock needs an integer grammar_version and a sha256`);
  }
  return lock;
}

/** The problems with the vectors and the lock in `root`, against `baseLockText` (null: no base lock). */
export function check(root, { baseLockText = null } = {}) {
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
    process.exit(0);
  }
  const problems = check(root, { baseLockText: base ? lockAt(root, base) : null });
  for (const p of problems) console.log(`::error::${p}`);
  if (problems.length) process.exit(1);
  console.log(`envelope vectors: match the lock${base ? ` and the base ${base}` : ' (no base given: the bump check needs --base)'}`);
}
