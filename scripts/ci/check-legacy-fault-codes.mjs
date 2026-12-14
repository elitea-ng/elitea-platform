#!/usr/bin/env node
// Old-style fault codes only shrink (FU-299), on every pull request (issue 3686).
//
// libs/go/faults TestLegacyCodesOnlyShrink freezes the old-style codes: a
// dotted or underscored string literal in a Rust `fn code`/`fn as_str` body,
// and a Go "reason" literal under services/elitea-main/internal/api. That Go
// test runs only in ci-go, whose path filter lists a few Rust files, so a
// Rust-only pull request merged a new literal and broke the gate for every
// later Go pull request (#3643, fixed by #3688). This check runs the same scan
// in the always tier (no-binaries.yml), with no Go build.
//
// The lists stay single-source in libs/go/faults, which both runs read:
//
//   - legacy-codes.txt     the frozen baseline: a new code fails, a line no
//                          source raises any more fails;
//   - contract-enums.txt   path:value pairs of published contract enums, not
//                          faults; a pair the source no longer holds fails;
//   - registry/*.json      a registered code is not a legacy code;
//   - the signal taxonomy  libs/jsonschema/audit/v1/signal-taxonomy.json: its
//                          types and dispositions pass in TAXONOMY_HOME only.
//
// libs/go/faults/testdata/legacy-scan-fixture.txt is the shared fixture: this
// scanner (check-legacy-fault-codes.test.mjs) and the Go one
// (TestLegacyScanFixture) must answer its "--- want" pairs exactly.
//
//   node scripts/ci/check-legacy-fault-codes.mjs          check
//   node scripts/ci/check-legacy-fault-codes.mjs --write  drop the lines no source
//                                                         raises any more; refuses
//                                                         while a new code is unregistered

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const FAULTS_DIR = 'libs/go/faults';
export const GO_REASON_DIR = 'services/elitea-main/internal/api';
export const TAXONOMY_PATH = 'libs/jsonschema/audit/v1/signal-taxonomy.json';
export const TAXONOMY_HOME = 'libs/rust/agent-runtime/src/security_signals.rs';
export const FIXTURE = `${FAULTS_DIR}/testdata/legacy-scan-fixture.txt`;
export const BASELINE_HEADER =
  '# Old-style codes frozen by FU-299 (TestLegacyCodesOnlyShrink). This file only shrinks:\n# register a code in libs/go/faults/registry instead of adding a line.\n';

// The directories the Go walk (gate_test.go sourceFiles) skips.
const SKIP_DIRS = new Set(['node_modules', 'target', 'vendor', '.git', 'dist', '.worktrees']);

// The rules of gate_test.go, in the same RE2-compatible spelling (\s is
// spelled as RE2's ASCII set).
const RUST_CODE_FN = /fn (code|as_str)\(&?self\) -> &'static str \{/g;
const STRING_LIT = /"([a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)*)"/g;
const GO_REASON_LIT = /"reason":[\t\n\f\r ]*"([a-z][a-z0-9_]*)"/g;
const LEGACY_CODE_OK = /^[a-z][a-z0-9_]*(\.[a-z0-9_]+)*$/;
// The path parts of a Rust file the scan does not read (gate_test.go
// rustExcluded): test files and the walk's skipped directories.
const RUST_EXCLUDED = ['_tests.rs', '/tests/', '/vendor/', '/target/', '/node_modules/', '/dist/', '/.worktrees/', '/.git/'];

/** The text between the brace at `open` and its match (to the end if none). */
export function braceBody(text, open) {
  let depth = 0;
  for (let i = open; i < text.length; i++) {
    if (text[i] === '{') depth++;
    else if (text[i] === '}') {
      depth--;
      if (depth === 0) return text.slice(open, i + 1);
    }
  }
  return text.slice(open);
}

/**
 * The old-style code literals of `files` ({rel, text}, rel a slash path from
 * the repository root) as a Set of "path:code".
 */
export function legacyPairs(files) {
  const found = new Set();
  for (const { rel, text } of files) {
    const slashed = `/${rel}`;
    if (rel.endsWith('.rs')) {
      if (RUST_EXCLUDED.some((part) => slashed.includes(part))) continue;
      for (const fn of text.matchAll(RUST_CODE_FN)) {
        const body = braceBody(text, fn.index + fn[0].length - 1);
        for (const m of body.matchAll(STRING_LIT)) {
          if (LEGACY_CODE_OK.test(m[1]) && /[._]/.test(m[1])) found.add(`${rel}:${m[1]}`);
        }
      }
    } else if (rel.endsWith('.go')) {
      if (!rel.startsWith(`${GO_REASON_DIR}/`) || rel.endsWith('_test.go')) continue;
      for (const m of text.matchAll(GO_REASON_LIT)) found.add(`${rel}:${m[1]}`);
    }
  }
  return found;
}

/**
 * The fixture format: a "--- file: <path>" line starts a file whose text runs
 * to the next marker line; the lines after "--- want" are the wanted pairs.
 */
export function parseScanFixture(text) {
  const files = [];
  const want = new Set();
  let current = null;
  let lines = [];
  let inWant = false;
  const flush = () => {
    if (current !== null) files.push({ rel: current, text: lines.join('\n') });
    current = null;
    lines = [];
  };
  for (const line of text.split('\n')) {
    if (line.startsWith('--- file: ')) {
      flush();
      inWant = false;
      current = line.slice('--- file: '.length).trim();
    } else if (line.trim() === '--- want') {
      flush();
      inWant = true;
    } else if (inWant) {
      if (line.trim() !== '') want.add(line.trim());
    } else if (current !== null) {
      lines.push(line);
    }
  }
  flush();
  return { files, want };
}

/** The non-comment, non-blank lines of a list file, as a Set. */
export function parseList(text) {
  return new Set(
    text
      .split('\n')
      .map((line) => line.trim())
      .filter((line) => line !== '' && !line.startsWith('#')),
  );
}

/** Every signal type and disposition of the published signal taxonomy. */
export function taxonomyWords(taxonomy) {
  const words = new Set();
  for (const entry of taxonomy.types ?? []) {
    if (entry.type) words.add(entry.type);
    for (const disposition of entry.dispositions ?? []) words.add(disposition);
  }
  if (words.size === 0) throw new Error(`${TAXONOMY_PATH} has no signal types`);
  return words;
}

const split = (pair) => {
  const at = pair.lastIndexOf(':');
  return [pair.slice(0, at), pair.slice(at + 1)];
};

/**
 * The gate itself. Answers {found, problems}: found maps each counted code to
 * the first path (sorted) that raises it; problems are the error lines.
 */
export function evaluate({ pairs, contractEnums, taxonomy, registered, baseline }) {
  const problems = [];
  for (const pair of [...contractEnums].sort()) {
    if (!pairs.has(pair)) problems.push(`contract-enums.txt lists "${pair}", which that source does not hold any more; delete the line`);
  }
  const found = new Map();
  for (const pair of [...pairs].sort()) {
    if (contractEnums.has(pair)) continue;
    const [where, code] = split(pair);
    if (where === TAXONOMY_HOME && taxonomy.has(code)) continue;
    if (!found.has(code)) found.set(code, where);
  }
  for (const code of [...found.keys()].sort()) {
    if (!baseline.has(code) && !registered.has(code)) {
      problems.push(`${found.get(code)}: "${code}" is a new unregistered code; add it to libs/go/faults/registry and use the generated constant`);
    }
  }
  for (const code of [...baseline].sort()) {
    if (!found.has(code)) problems.push(`legacy-codes.txt lists "${code}", which no source raises any more; delete the line`);
  }
  return { found, problems };
}

/**
 * The baseline --write may write: the old lines a source still raises, sorted.
 * It never adds a line, so a new unregistered code is refused (the new-code
 * problems), not frozen.
 */
export function shrunkBaseline(baseline, found, problems) {
  return {
    codes: [...baseline].filter((code) => found.has(code)).sort(),
    refused: problems.filter((p) => p.includes(' is a new unregistered code')),
  };
}

/** Every file under dir ending in ext, as absolute paths, skipping SKIP_DIRS. */
export function sourceFiles(dir, ext) {
  const out = [];
  const walk = (at) => {
    let entries;
    try {
      entries = fs.readdirSync(at, { withFileTypes: true });
    } catch {
      return;
    }
    for (const entry of entries) {
      const full = path.join(at, entry.name);
      if (entry.isDirectory()) {
        if (!SKIP_DIRS.has(entry.name)) walk(full);
      } else if (entry.name.endsWith(ext)) {
        out.push(full);
      }
    }
  };
  walk(dir);
  return out;
}

/** Reads the tree and the lists of repo. */
export function read(repo) {
  // A file that cannot be read is skipped, as gate_test.go legacyCodes does.
  const files = [];
  for (const full of [...sourceFiles(repo, '.rs'), ...sourceFiles(path.join(repo, GO_REASON_DIR), '.go')]) {
    let text;
    try {
      text = fs.readFileSync(full, 'utf8');
    } catch {
      continue;
    }
    files.push({ rel: path.relative(repo, full).split(path.sep).join('/'), text });
  }
  const faults = path.join(repo, FAULTS_DIR);
  const registered = new Set();
  for (const name of fs.readdirSync(path.join(faults, 'registry')).filter((n) => n.endsWith('.json'))) {
    const file = JSON.parse(fs.readFileSync(path.join(faults, 'registry', name), 'utf8'));
    for (const entry of file.entries ?? []) registered.add(entry.code);
  }
  if (registered.size === 0) throw new Error(`${FAULTS_DIR}/registry holds no code`);
  const list = (name) => {
    const file = path.join(faults, name);
    return fs.existsSync(file) ? parseList(fs.readFileSync(file, 'utf8')) : new Set();
  };
  return {
    pairs: legacyPairs(files),
    contractEnums: list('contract-enums.txt'),
    taxonomy: taxonomyWords(JSON.parse(fs.readFileSync(path.join(repo, TAXONOMY_PATH), 'utf8'))),
    registered,
    baseline: list('legacy-codes.txt'),
  };
}

export function check(repo) {
  return evaluate(read(repo));
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const { found, problems } = check(repo);
  if (process.argv.includes('--write')) {
    const { codes, refused } = shrunkBaseline(read(repo).baseline, found, problems);
    if (refused.length > 0) {
      for (const p of refused) console.error(`::error::${p}`);
      console.error('--write only drops lines: register the new codes first.');
      process.exit(1);
    }
    fs.writeFileSync(path.join(repo, FAULTS_DIR, 'legacy-codes.txt'), `${BASELINE_HEADER}${codes.join('\n')}\n`);
    console.log(`legacy-codes.txt shrunk to ${codes.length} codes; review the diff`);
    process.exit(0);
  }
  for (const p of problems) console.error(`::error::${p}`);
  if (problems.length > 0) {
    console.error('Old-style fault codes only shrink: register a new code in libs/go/faults/registry (FU-299; see scripts/ci/check-legacy-fault-codes.mjs).');
    process.exit(1);
  }
  console.log(`legacy fault codes: ${found.size} found, none new, none stale`);
}
