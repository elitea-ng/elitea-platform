// node --test scripts/ci/check-retention-classes.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { check, compare, enforcedByClasses, goClasses, sqlClasses, webClasses } from './check-retention-classes.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

const GO = `
const (
	ClassConversation   DataClass = "conversation"
	ClassSecuritySignal DataClass = "security_signal"
)

var Classes = []DataClass{
	ClassConversation, ClassSecuritySignal,
}
`;
const SQL = [
  { name: '0195_retention_policy.sql', text: "data_class text NOT NULL CHECK (data_class IN ('conversation'))" },
  { name: '0300_x.sql', text: "-- data_class IN ('ignored')\nCHECK (data_class IN (\n 'conversation',\n 'security_signal'))" },
];
const WEB = `export function classLabel(dataClass: string): string {
  switch (dataClass) {
    case 'conversation':
      return 'Conversations';
    case 'security_signal':
      return 'Security signals';
    default:
      return dataClass;
  }
}

function other(x: string) {
  switch (x) {
    case 'not_a_class':
      return 1;
  }
}
`;
const HANDLER = `var enforcedBy = map[retention.DataClass]string{
	retention.ClassConversation:   "routine",
	retention.ClassSecuritySignal: "not enforced yet",
}
`;

function lists(overrides = {}) {
  return {
    sql: sqlClasses(overrides.sql ?? SQL),
    go: goClasses(overrides.go ?? GO),
    web: webClasses(overrides.web ?? WEB),
    enforcedBy: enforcedByClasses(overrides.handler ?? HANDLER, overrides.go ?? GO),
  };
}

test('a newer migration that only tests a row class is not the CHECK', () => {
  const sql = [...SQL, { name: '0391_z.sql', text: "v := NEW.scope = 'platform' AND NEW.data_class IN ('admin_audit', 'security_audit');" }];
  assert.deepEqual(sqlClasses(sql), ['conversation', 'security_signal']);
});

test('a CHECK in lower case or with the column in parentheses is still the CHECK', () => {
  for (const text of [
    "check (data_class in ('conversation', 'step_record'))",
    "CHECK ((data_class) IN ('conversation', 'step_record'))",
  ]) {
    const sql = [...SQL, { name: '0392_w.sql', text }];
    assert.deepEqual(sqlClasses(sql), ['conversation', 'step_record'], text);
  }
});

test('the parsers read the newest CHECK, the Go list, the label switch and the map', () => {
  assert.deepEqual(lists(), {
    sql: ['conversation', 'security_signal'],
    go: ['conversation', 'security_signal'],
    web: ['conversation', 'security_signal'],
    enforcedBy: ['conversation', 'security_signal'],
  });
  assert.deepEqual(compare(lists()), []);
});

test('a class missing from the SQL CHECK fails, naming the class', () => {
  const sql = [...SQL, { name: '0301_y.sql', text: "CHECK (data_class IN ('conversation'))" }];
  const problems = compare(lists({ sql }));
  assert.equal(problems.length, 1);
  assert.match(problems[0], /security_signal .* missing from sql$/);
});

test('a class missing from the Go Classes list fails, naming the class', () => {
  const go = GO.replace('ClassConversation, ClassSecuritySignal,', 'ClassConversation,');
  const problems = compare(lists({ go }));
  assert.equal(problems.length, 1);
  assert.match(problems[0], /security_signal .* missing from go$/);
});

test('a class missing from the web label switch fails, naming the class', () => {
  const web = WEB.replace("    case 'security_signal':\n      return 'Security signals';\n", '');
  const problems = compare(lists({ web }));
  assert.equal(problems.length, 1);
  assert.match(problems[0], /security_signal .* missing from web$/);
});

test('a class missing from the enforcedBy map fails, naming the class', () => {
  const handler = HANDLER.replace('\tretention.ClassSecuritySignal: "not enforced yet",\n', '');
  const problems = compare(lists({ handler }));
  assert.equal(problems.length, 1);
  assert.match(problems[0], /security_signal .* missing from enforcedBy$/);
});

test('this repository passes', () => {
  assert.deepEqual(check(REPO), []);
});
