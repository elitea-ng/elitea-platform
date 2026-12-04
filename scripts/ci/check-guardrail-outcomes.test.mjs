// node --test scripts/ci/check-guardrail-outcomes.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import {
  check,
  checkMapping,
  compare,
  goList,
  goMapping,
  openapiEnum,
  registryDispositions,
  schemaDispositions,
  sqlValues,
} from './check-guardrail-outcomes.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

const LIB = `
const (
	ActionBlock = "block"
	ActionFlag  = "flag"
)

const (
	// Pass: nothing.
	Pass    = "pass"
	Blocked = "blocked"
)

const (
	DispositionBlocked  = "blocked"
	DispositionObserved = "observed"
)

func Actions() []string {
	return []string{ActionBlock, ActionFlag}
}

func Outcomes() []string {
	return []string{Pass, Blocked}
}

func Dispositions() []string {
	return []string{
		DispositionBlocked, DispositionObserved,
	}
}

func Disposition(outcome string) (string, bool) {
	switch outcome {
	case Blocked:
		return DispositionBlocked, true
	}
	return "", false
}
`;

test('reads the lists of the library', () => {
  assert.deepEqual(goList(LIB, 'Actions'), ['block', 'flag']);
  assert.deepEqual(goList(LIB, 'Outcomes'), ['pass', 'blocked']);
  assert.deepEqual(goList(LIB, 'Dispositions'), ['blocked', 'observed']);
  assert.deepEqual([...goMapping(LIB)], [['blocked', 'blocked']]);
  assert.throws(() => goList(LIB, 'Nothing'), /no Nothing\(\) list/);
});

test('reads the newest CHECK of the verdict table only', () => {
  const files = [
    { name: '0214_g.sql', text: "CREATE TABLE gateway.guardrail_verdicts (outcome text CHECK (outcome IN ('pass')))" },
    {
      name: '0247_g.sql',
      text: "-- outcome IN ('ignored')\nALTER TABLE gateway.guardrail_verdicts ADD CONSTRAINT guardrail_verdicts_outcome_check CHECK (outcome IN (\n 'pass', 'blocked'))",
    },
    { name: '0300_other.sql', text: "CREATE TABLE x (outcome text CHECK (outcome IN ('rejected')))" },
    // A later file that names the verdict table and checks another table's
    // column of the same name is not read as the verdict CHECK.
    {
      name: '0301_both.sql',
      text: "-- reads gateway.guardrail_verdicts\nSELECT 1 FROM gateway.guardrail_verdicts;\nCREATE TABLE y (outcome text CHECK (outcome IN ('nope')));",
    },
  ];
  assert.deepEqual(sqlValues(files, 'outcome'), ['pass', 'blocked']);
  assert.throws(() => sqlValues(files, 'action'), /no action CHECK/);
  // The table's own column CHECK counts when no named one follows.
  assert.deepEqual(sqlValues(files.slice(0, 1), 'outcome'), ['pass']);
});

test('reads the contract enums of RunGuardrailVerdict', () => {
  const yaml = `components:
  schemas:
    Other:
      properties:
        outcome: { type: string, enum: [nope] }
    RunGuardrailVerdict:
      type: object
      properties:
        action: { type: string, enum: [block, flag] }
        outcome: { type: string, enum: [pass, blocked] }
    After:
      type: object
`;
  assert.deepEqual(openapiEnum(yaml, 'outcome'), ['pass', 'blocked']);
  assert.deepEqual(openapiEnum(yaml, 'action'), ['block', 'flag']);
});

test('reads the schema and the registry dispositions', () => {
  assert.deepEqual(schemaDispositions('{"a":{"b":{"disposition":{"enum":["blocked","observed"]}}}}'), ['blocked', 'observed']);
  const registry = `
const (
	DispositionBlocked  Disposition = guardrailoutcome.DispositionBlocked
	DispositionObserved Disposition = guardrailoutcome.DispositionObserved
)

var dispositions = []Disposition{
	DispositionBlocked, DispositionObserved,
}
`;
  assert.deepEqual(registryDispositions(registry, LIB), ['blocked', 'observed']);
  const literal = registry.replace('guardrailoutcome.DispositionObserved', '"observed"');
  assert.throws(() => registryDispositions(literal, LIB), /not as a guardrailoutcome constant/);
});

test('names the value and the lists that lack it', () => {
  assert.deepEqual(compare('outcome', { go: ['pass', 'blocked'], sql: ['pass', 'blocked'] }), []);
  assert.deepEqual(compare('outcome', { go: ['pass', 'blocked', 'warned'], sql: ['pass', 'blocked'], openapi: ['pass'] }), [
    'outcome blocked is in go, sql but missing from openapi',
    'outcome warned is in go but missing from sql, openapi',
  ]);
});

test('every outcome but pass maps to a listed disposition', () => {
  assert.deepEqual(checkMapping(['pass', 'blocked'], ['blocked'], new Map([['blocked', 'blocked']])), []);
  assert.deepEqual(checkMapping(['pass', 'blocked', 'warned'], ['blocked'], new Map([['pass', 'blocked'], ['blocked', 'kaput']])), [
    'outcome pass maps to a disposition: a pass is never a signal',
    'outcome warned has no disposition in Disposition()',
    'outcome blocked maps to kaput, which is not a disposition',
  ]);
});

test('the repository agrees', () => {
  assert.deepEqual(check(REPO), []);
});
