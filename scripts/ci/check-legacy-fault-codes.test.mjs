// node --test scripts/ci/check-legacy-fault-codes.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { FIXTURE, TAXONOMY_HOME, braceBody, check, evaluate, legacyPairs, parseList, parseScanFixture, read, shrunkBaseline, taxonomyWords } from './check-legacy-fault-codes.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

const gate = (overrides = {}) =>
  evaluate({
    pairs: new Set(),
    contractEnums: new Set(),
    taxonomy: new Set(['egress.host_refused', 'approval_required', 'tool.denied']),
    registered: new Set(),
    baseline: new Set(),
    ...overrides,
  });

test('the scan answers exactly the shared fixture pairs TestLegacyScanFixture answers', () => {
  const { files, want } = parseScanFixture(fs.readFileSync(path.join(REPO, FIXTURE), 'utf8'));
  assert.ok(files.length > 0 && want.size > 0, 'the fixture holds files and wanted pairs');
  assert.deepEqual([...legacyPairs(files)].sort(), [...want].sort());
});

test('a new underscored literal in an as_str body fails (the #3643 case)', () => {
  const rel = 'libs/rust/code-parsers/src/python/facts.rs';
  const before = 'impl K { fn as_str(&self) -> &\'static str { match self { K::A => "parameter" } } }';
  const after = before.replace('"parameter"', '"parameter", K::B => "return_annotation"');
  assert.deepEqual(gate({ pairs: legacyPairs([{ rel, text: before }]) }).problems, []);
  const { problems } = gate({ pairs: legacyPairs([{ rel, text: after }]) });
  assert.equal(problems.length, 1);
  assert.match(problems[0], /facts\.rs: "return_annotation" is a new unregistered code/);
});

test('a baselined, registered or contract-enum literal passes; a stale baseline or contract line fails', () => {
  const pairs = new Set(['a/x.rs:old.code', 'a/x.rs:new.registered', 'a/x.rs:wire_value']);
  assert.deepEqual(
    gate({ pairs, baseline: new Set(['old.code']), registered: new Set(['new.registered']), contractEnums: new Set(['a/x.rs:wire_value']) }).problems,
    [],
  );
  const { problems } = gate({
    pairs: new Set(['a/x.rs:old.code']),
    baseline: new Set(['old.code', 'gone.code']),
    contractEnums: new Set(['a/x.rs:gone_value']),
  });
  assert.deepEqual(problems, [
    'contract-enums.txt lists "a/x.rs:gone_value", which that source does not hold any more; delete the line',
    'legacy-codes.txt lists "gone.code", which no source raises any more; delete the line',
  ]);
});

test('a contract-enum pair exempts only its own file', () => {
  const pairs = new Set(['a/x.rs:wire_value', 'a/y.rs:wire_value']);
  const { problems } = gate({ pairs, contractEnums: new Set(['a/x.rs:wire_value']) });
  assert.deepEqual(problems, ['a/y.rs: "wire_value" is a new unregistered code; add it to libs/go/faults/registry and use the generated constant']);
});

test('taxonomy words pass only in the taxonomy home; a made-up word beside them fails', () => {
  const pairs = new Set([
    `${TAXONOMY_HOME}:egress.host_refused`,
    `${TAXONOMY_HOME}:approval_required`,
    `${TAXONOMY_HOME}:egress.made_up_reason`,
    `${TAXONOMY_HOME}:sandbox.not_in_taxonomy`,
    'libs/rust/elsewhere/src/example.rs:tool.denied',
  ]);
  const codes = gate({ pairs }).problems.map((p) => /"([^"]+)" is a new/.exec(p)[1]);
  assert.deepEqual(codes, ['egress.made_up_reason', 'sandbox.not_in_taxonomy', 'tool.denied']);
});

test('the readers: brace bodies, list files and the taxonomy', () => {
  assert.equal(braceBody('x { a { b } c } d', 2), '{ a { b } c }');
  assert.equal(braceBody('{ open', 0), '{ open');
  assert.deepEqual([...parseList('# c\n\n  one \ntwo\n')], ['one', 'two']);
  assert.deepEqual([...taxonomyWords({ types: [{ type: 't.a', dispositions: ['d_one'] }] })].sort(), ['d_one', 't.a']);
  assert.throws(() => taxonomyWords({ types: [] }), /no signal types/);
});

test('the real tree passes and the lists are read from libs/go/faults', () => {
  const state = read(REPO);
  // The baseline and contract-enums lists may empty out as the sweep migrates
  // codes; only the registry and the taxonomy are always there.
  assert.ok(state.registered.size > 0);
  assert.ok(state.taxonomy.has('egress.host_refused'));
  assert.deepEqual(check(REPO).problems, []);
});

test('the walk finds a new literal on disk and skips test and vendored files', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'legacy-codes-'));
  try {
    const put = (rel, text) => {
      fs.mkdirSync(path.dirname(path.join(root, rel)), { recursive: true });
      fs.writeFileSync(path.join(root, rel), text);
    };
    put('libs/go/faults/registry/main.json', JSON.stringify({ entries: [{ code: 'known.code' }] }));
    put('libs/go/faults/legacy-codes.txt', '# header\n');
    put('libs/jsonschema/audit/v1/signal-taxonomy.json', JSON.stringify({ types: [{ type: 'egress.host_refused' }] }));
    const body = 'impl K { fn as_str(&self) -> &\'static str { "fresh.code" } }';
    put('libs/rust/x/src/lib.rs', body);
    put('libs/rust/x/tests/it.rs', body.replace('fresh', 'test'));
    put('libs/rust/x/vendor/y/lib.rs', body.replace('fresh', 'vendored'));
    put('services/elitea-main/internal/api/h.go', '{"reason": "api_reason"}');
    const { problems } = check(root);
    assert.deepEqual(
      problems.map((p) => /"([^"]+)" is a new/.exec(p)?.[1]),
      ['api_reason', 'fresh.code'],
    );
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('--write only drops lines and refuses while a new code is unregistered', () => {
  const baseline = new Set(['kept.code', 'gone.code']);
  const pairs = new Set(['a/x.rs:kept.code', 'a/x.rs:brand_new_code']);
  const { found, problems } = gate({ pairs, baseline });
  const { codes, refused } = shrunkBaseline(baseline, found, problems);
  assert.deepEqual(codes, ['kept.code']);
  assert.equal(refused.length, 1);
  assert.match(refused[0], /"brand_new_code" is a new unregistered code/);
  const clean = gate({ pairs: new Set(['a/x.rs:kept.code']), baseline });
  assert.deepEqual(shrunkBaseline(baseline, clean.found, clean.problems), { codes: ['kept.code'], refused: [] });
});

test('an unreadable source file is skipped, not a crash', { skip: process.platform === 'win32' }, () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'legacy-codes-'));
  try {
    const put = (rel, text) => {
      fs.mkdirSync(path.dirname(path.join(root, rel)), { recursive: true });
      fs.writeFileSync(path.join(root, rel), text);
    };
    put('libs/go/faults/registry/main.json', JSON.stringify({ entries: [{ code: 'known.code' }] }));
    put('libs/jsonschema/audit/v1/signal-taxonomy.json', JSON.stringify({ types: [{ type: 'egress.host_refused' }] }));
    fs.mkdirSync(path.join(root, 'libs/rust/x/src'), { recursive: true });
    fs.symlinkSync(path.join(root, 'missing'), path.join(root, 'libs/rust/x/src/dangling.rs'));
    assert.deepEqual(check(root).problems, []);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});
