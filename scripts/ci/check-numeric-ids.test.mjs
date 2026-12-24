// The scenarios of check-numeric-ids.mjs (issue #4462).
//
//   node --test scripts/ci/check-numeric-ids.test.mjs

import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import { advice, areaOf, BLOCKING, CLOSED, CLOSED_RUST, closedUses, EXCEPTIONS, compare, isObjectID, isProvisionalObjectID, languageOf, LIST_PATH, listedColumns, render, scan, scanTsParse } from './check-numeric-ids.mjs';

const SCRIPT = fileURLToPath(new URL('./check-numeric-ids.mjs', import.meta.url));
const ROOT = path.resolve(path.dirname(SCRIPT), '../..');
const GO = 'services/elitea-main/internal/a/a.go';
const SHARED = 'services/elitea-main/migrations/shared/0900_x.sql';
const TENANT = 'services/elitea-main/migrations/tenant/0900_x.sql';
const OPENAPI = 'services/elitea-main/api/openapi/v2.yaml';

const LISTED = listedColumns(JSON.stringify([
  { scope: 'shared', table: 'elitea_x.jobs', column: 'project_id' },
  { scope: 'project', table: 'widgets', column: 'application_id' },
  { scope: 'project', table: 'widgets', column: 'settings', path: '$.toolkit_id' },
]));

const ROOT_OF_REPO = (git) => git('rev-parse', '--show-toplevel').toString().trim();
// The names of the objects of epic #4672 only warn: `names` and `grows` leave them out, and the
// `provisional` helpers read only them.
const names = (file, text) => scan(file, text, LISTED).filter((use) => !use.provisional).map((use) => use.name);
const provisionalNames = (file, text) => scan(file, text, LISTED).filter((use) => use.provisional).map((use) => use.name);
const grows = (file, base, head) => compare([{ file, base, head }], LISTED).filter((group) => !group.provisional).map((group) => group.kind);

test('an integer id column that is not in the list fails, and the message holds the entry', () => {
  const sql = 'CREATE TABLE IF NOT EXISTS elitea_x.runs (\n    id bigserial PRIMARY KEY,\n    application_id bigint NOT NULL,\n    note text\n);\n';
  const [group] = compare([{ file: SHARED, base: null, head: sql }], LISTED);
  assert.equal(group.kind, 'column');
  assert.equal(group.added[0].line, 3);
  const text = render([group]);
  assert.match(text, /"scope":"shared","table":"elitea_x\.runs","column":"application_id","type":"bigint"/);
  assert.match(text, /id_columns\.json/);
});

test('a new integer id in Go fails', () => {
  assert.deepEqual(grows(GO, 'package a\n', 'package a\n\nfunc f(projectID int64) {}\n'), ['go']);
});

test('a new integer id in Rust fails', () => {
  assert.deepEqual(grows('libs/rust/x/src/a.rs', '', 'pub struct A {\n    pub toolkit_id: Option<i64>,\n}\n'), ['rust']);
});

test('a new integer id in TypeScript fails', () => {
  assert.deepEqual(grows('apps/elitea-web/src/a.ts', '', 'export interface A {\n  conversationId: number;\n}\n'), ['ts']);
});

test('a repeated integer list of ancestor ids in a proto file fails', () => {
  assert.deepEqual(grows('libs/proto/a/v1/a.proto', '', 'message A {\n  repeated int64 active_ancestor_ids = 7;\n}\n'), ['proto']);
  assert.deepEqual(names('libs/proto/a/v1/a.proto', 'message A {\n  repeated string active_ancestor_ids = 19;\n}\n'), []);
});

test('a new integer id in a proto file fails', () => {
  assert.deepEqual(grows('libs/proto/a/v1/a.proto', '', 'message A {\n  int64 skill_id = 1;\n}\n'), ['proto']);
});

test('a new integer id in v2.yaml fails', () => {
  assert.deepEqual(grows(OPENAPI, '', '      properties:\n        version_id:\n          type: integer\n'), ['openapi']);
});

test('a schema name built or parsed outside the package fails in Go, Rust and TypeScript', () => {
  for (const line of [
    'x := fmt.Sprintf("p_%d", id)', 'x := "p_" + id', 'id := strings.TrimPrefix(schema, "p_")',
    'q := `SELECT 1 FROM x WHERE nspname = \'p_\' || id`', "q := `WHERE nspname ~ '^p_[0-9]+$'`", 'x := "p_1"',
    'q := fmt.Sprintf("SELECT 1 FROM p_%d.skills", id)',
  ]) {
    assert.deepEqual(grows(GO, '', `package a\n\nfunc f() {\n\t${line}\n}\n`), ['schema'], line);
  }
  assert.deepEqual(grows('libs/rust/x/src/a.rs', '', 'let s = format!("p_{project}");\n'), ['schema']);
  assert.deepEqual(grows('apps/elitea-web/src/a.ts', '', 'const s = `p_${project}.skills`;\n'), ['schema']);
});

test('the packages that own the schema name pass', () => {
  assert.deepEqual(names('libs/go/tenantschema/tenantschema.go', 'package t\n\nconst prefix = "p_"\n'), []);
});

test('ordinary text with p_ is not a schema name', () => {
  for (const line of ['x := "http_%d"', 'x := strings.TrimPrefix(key, "mcp_")', 'x := "top_p_value"', '// a schema is p_%d']) {
    assert.deepEqual(names(GO, `package a\n\nfunc f() {\n\t${line}\n}\n`), [], line);
  }
});

test('listed columns pass, shared by full name and per project by table name', () => {
  assert.deepEqual(names(SHARED, 'CREATE TABLE elitea_x.jobs (project_id bigint);'), []);
  assert.deepEqual(names(TENANT, 'ALTER TABLE widgets\n  ADD COLUMN IF NOT EXISTS application_id integer;'), []);
  assert.deepEqual(names(SHARED, "EXECUTE format('CREATE TABLE %I.widgets (application_id integer)', s);"), []);
});

test('a JSON path in the list does not cover a column', () => {
  assert.deepEqual(names(TENANT, 'ALTER TABLE widgets ADD COLUMN settings_id bigint, ADD toolkit_id int[];'), ['settings_id', 'toolkit_id']);
});

test('every integer id column needs an entry, also for an object that stays', () => {
  assert.deepEqual(names(SHARED, 'CREATE TABLE elitea_x.a (message_id bigint, owner_ids integer[]);'), ['message_id', 'owner_ids']);
});

test('columns of other types, comments and other statements are not integer id columns', () => {
  const sql = '-- project_id bigint\nCREATE TABLE elitea_x.a (project_uuid uuid, conversation_id uuid, note text);\n'
    + 'CREATE INDEX a_idx ON elitea_x.a (conversation_id);\nALTER TABLE elitea_x.a ADD CONSTRAINT c CHECK (project_id > 0);\n';
  assert.deepEqual(names(SHARED, sql), []);
});

test('an entry added by the same pull request covers its column', () => {
  const sql = 'CREATE TABLE elitea_x.jobs (project_id bigint);';
  assert.deepEqual(grows(SHARED, null, sql), []);
});

test('grouped parameters, pointers, slices and null types count in Go', () => {
  const go = 'package a\n\ntype A struct {\n\tToolkitIDs []int64\n\tAgentID *int64\n\tSkillID sql.NullInt64\n}\n\nfunc f(projectID, userID int64) {}\n';
  assert.deepEqual(names(GO, go), ['ToolkitIDs', 'AgentID', 'SkillID', 'projectID']);
});

test('id types, text ids and ids of other objects pass', () => {
  assert.deepEqual(names(GO, 'package a\n\ntype ProjectID int64\n\nfunc f(p ProjectID, projectID string, userID, messageID, folderID int64) {}\n'), []);
  assert.deepEqual(names('apps/elitea-web/src/a.ts', 'const a: { projectId: string; userId: number } = b;\n'), []);
  assert.deepEqual(names('libs/proto/a/v1/a.proto', 'message A {\n  string project_id = 1;\n  int64 user_id = 2;\n}\n'), []);
  assert.deepEqual(names(OPENAPI, '        project_id:\n          type: string\n        size:\n          type: integer\n'), []);
});

test('the name of a qualified id type in a parameter list is not a parameter name', () => {
  assert.deepEqual(names(GO, 'package a\n\nfunc f(projectID objectids.ProjectID, actorUserID int64) {}\n'), []);
  assert.deepEqual(names(GO, 'package a\n\nfunc f(a objectids.ProjectID, toolkitID int64) {}\n'), ['toolkitID']);
});

test('a renamed variable in a destructuring pattern is not a type', () => {
  const file = 'apps/elitea-web/src/a.ts';
  assert.deepEqual(names(file, 'const { conversation_id: number, name } = value as { readonly conversation_id?: unknown };\n'), []);
  assert.deepEqual(names(file, 'const { a }: { projectId: number } = value;\n'), ['projectId']);
});

test('an id of another product passes when its name says so', () => {
  assert.equal(isObjectID('jiraProjectID'), false);
  assert.equal(isObjectID('qtest_project_id'), false);
  assert.equal(isObjectID('model_project_id'), true);
  assert.equal(isObjectID('user_id'), false);
  // A listing and its versions keep their numbers (ADR-0068).
  assert.equal(isObjectID('listing_version_id'), false);
  assert.equal(isObjectID('listingVersionId'), false);
  assert.equal(isObjectID('version_id'), true);
  assert.equal(isObjectID('listing_agent_id'), true);
  assert.equal(isObjectID('listingApplicationId'), true);
  assert.equal(isObjectID('listing_toolkit_id'), true);
});

test('a parameter, a list and an inline schema count in v2.yaml', () => {
  const yaml = '      parameters:\n        - name: project_id\n          in: path\n          schema:\n            type: integer\n'
    + '      x:\n        skill_ids:\n          type: array\n          items:\n            type: integer\n'
    + '        toolkit_id: { type: integer }\n';
  assert.deepEqual(names(OPENAPI, yaml), ['project_id', 'skill_ids', 'toolkit_id']);
});

test('test code and generated code are not read', () => {
  for (const file of [
    'services/elitea-main/internal/a/a_test.go', 'services/elitea-main/internal/db/sqlcgen/a.go', 'libs/rust/x/tests/a.rs',
    'apps/elitea-web/src/a.test.tsx', 'apps/elitea-web/src/api/generated/a.ts', 'libs/rust/vendor/x/src/a.rs', 'docs/a.md',
  ]) {
    assert.equal(languageOf(file), null, file);
  }
  assert.deepEqual(names('libs/rust/x/src/a.rs', '#[cfg(test)]\nmod tests {\n    fn f(project_id: i64) {}\n}\n'), []);
});

test('moved lines, a renamed file and a split file pass', () => {
  const use = 'func f(projectID int64) {}\n';
  assert.deepEqual(grows(GO, `package a\n${use}`, `package a\n\n\n\n// moved\n${use}`), []);
  const split = [
    { file: 'services/elitea-main/internal/a/a.go', base: `${use}${use}`, head: null },
    { file: 'services/elitea-main/internal/b/b.go', base: null, head: use },
    { file: 'services/elitea-main/internal/c/c.go', base: null, head: use },
  ];
  assert.deepEqual(compare(split), []);
});

test('fewer uses pass, and a removal in another area does not pay for an addition', () => {
  assert.deepEqual(grows(GO, 'func f(projectID, agentID int64) {}\n', 'func f(projectID int64) {}\n'), []);
  const files = [
    { file: 'libs/go/x/x.go', base: 'func f(projectID int64) {}\n', head: '' },
    { file: GO, base: '', head: 'func f(projectID int64) {}\n' },
  ];
  assert.deepEqual(compare(files).map((group) => group.area), ['services/elitea-main']);
  assert.equal(areaOf('libs/go/x/x.go'), 'libs/go');
});

test('the report names the added use and not the old ones', () => {
  const old = 'func f(projectID int64) {}\n';
  const [group] = compare([{ file: GO, base: old, head: `${old}func g(agentID int64) {}\n` }]);
  assert.deepEqual(group.added.map((use) => `${use.line} ${use.name}`), ['2 agentID']);
});

test('every kind has advice', () => {
  for (const kind of ['column', 'go', 'rust', 'ts', 'tsparse', 'proto', 'openapi', 'schema']) {
    assert.ok(advice(kind, []).join(' ').length > 80, kind);
  }
});

test('a new integer id in a closed handler package is refused, and so is an old one', () => {
  const dir = 'services/elitea-main/internal/api/v2/closedpkg';
  const closed = [dir];
  const files = ['package closedpkg\n\nfunc ok(projectID objectids.ProjectID) {}\n', 'package closedpkg\n\nfunc old(conversationID int64) {}\n'];
  withRepository(({ git, write }) => {
    write(`${dir}/a.go`, files[0]);
    git('add', '-A');
    git('commit', '-qm', 'typed', '--no-verify');
    assert.deepEqual(closedUses(ROOT_OF_REPO(git), 'HEAD', closed, EXCEPTIONS, []), { groups: [], missing: [] });
    // The old line is not in the change of this commit: the baseline is empty, not the base commit.
    write(`${dir}/b.go`, files[1]);
    git('add', '-A');
    git('commit', '-qm', 'plain', '--no-verify');
    const { groups } = closedUses(ROOT_OF_REPO(git), 'HEAD', closed, EXCEPTIONS, []);
    assert.equal(groups.length, 1);
    assert.equal(groups[0].added[0].name, 'conversationID');
    assert.match(render(groups), /closed package/);
    write(`${dir}/b.go`, 'package closedpkg\n');
    git('commit', '-qam', 'typed again', '--no-verify');
    assert.deepEqual(closedUses(ROOT_OF_REPO(git), 'HEAD', closed, EXCEPTIONS, []).groups, []);
  });
});

test('a named exception allows exactly its line and no other name in its file', () => {
  const entry = { file: 'services/elitea-main/internal/x/changes.go', name: 'entityID', reason: 'a kind column names it' };
  const dir = entry.file.slice(0, entry.file.lastIndexOf('/'));
  for (const each of EXCEPTIONS) assert.ok(each.reason && !each.issue && each.name && each.file);
  withRepository(({ git, write }) => {
    write(entry.file, `package p\n\nfunc f() {\n\tvar ${entry.name} int64\n}\n`);
    git('add', '-A');
    git('commit', '-qm', 'excepted');
    assert.deepEqual(closedUses(ROOT_OF_REPO(git), 'HEAD', [dir], [entry], []).groups, []);
    write(entry.file, `package p\n\nfunc f() {\n\tvar ${entry.name} int64\n\tvar versionID int64\n}\n`);
    git('commit', '-qam', 'second');
    const { groups } = closedUses(ROOT_OF_REPO(git), 'HEAD', [dir], [entry], []);
    assert.equal(groups.length, 1);
    assert.equal(groups[0].added[0].name, 'versionID');
  });
});

test('a closed package that is gone is reported and a subpackage is not part of it', () => {
  withRepository(({ git, write }) => {
    write('services/elitea-main/internal/x/sub/a.go', 'package sub\n\nfunc f(projectID int64) {}\n');
    git('add', '-A');
    git('commit', '-qm', 'sub', '--no-verify');
    const root = ROOT_OF_REPO(git);
    assert.deepEqual(closedUses(root, 'HEAD', ['services/elitea-main/internal/x'], EXCEPTIONS, []).missing, ['services/elitea-main/internal/x']);
    assert.deepEqual(closedUses(root, 'HEAD', ['services/elitea-main/internal/x/sub'], EXCEPTIONS, []).groups.length, 1);
  });
});

test('the command exits 1 for a closed package even when the pull request did not touch the line', () => {
  withRepository(({ git, write, run }) => {
    const dir = CLOSED[0];
    write(`${dir}/handler.go`, 'package x\n\nfunc f(conversationID int64) {}\n');
    git('add', '-A');
    git('commit', '-qm', 'reopened', '--no-verify');
    write('services/elitea-main/internal/b/b.go', 'package b\n');
    git('add', '-A');
    git('commit', '-qm', 'another file', '--no-verify');
    const result = run();
    assert.equal(result.status, 1);
    assert.match(result.stderr, /^::error file=.*handler\.go,line=3::/m);
  });
});

test('an interface of a closed package is read like the rest of the package', () => {
  const text = 'package a\n\ntype Store interface {\n\tGet(ctx context.Context, projectID int64) error\n\tList(\n\t\ttoolkitID int64,\n\t) error\n}\n\ntype Row struct {\n\tProjectID int64\n}\n\nfunc f(skillID int64) {}\n';
  assert.deepEqual(scan(GO, text).map((use) => use.line), [4, 6, 11, 14]);
  withRepository(({ git, write }) => {
    const dir = 'services/elitea-main/internal/x';
    write(`${dir}/store.go`, text);
    git('add', '-A');
    git('commit', '-qm', 'port', '--no-verify');
    const { groups } = closedUses(ROOT_OF_REPO(git), 'HEAD', [dir], EXCEPTIONS, []);
    assert.deepEqual(groups[0].added.map((use) => use.line), [4, 6, 11, 14]);
  });
});

test('a plain id in a closed Rust crate is refused anywhere below it, and a crate that is gone is reported', () => {
  const dir = 'libs/rust/closedcrate';
  withRepository(({ git, write }) => {
    const root = ROOT_OF_REPO(git);
    write(`${dir}/src/lib.rs`, 'pub fn ok(project_id: ProjectId) {}\n');
    write(`${dir}/src/deep/mod.rs`, 'pub fn old(toolkit_id: i64) {}\n');
    git('add', '-A');
    git('commit', '-qm', 'crate', '--no-verify');
    const { groups, missing } = closedUses(root, 'HEAD', [], EXCEPTIONS, [dir]);
    assert.deepEqual(missing, []);
    assert.equal(groups.length, 1);
    assert.equal(groups[0].kind, 'rust');
    assert.equal(groups[0].added[0].file, `${dir}/src/deep/mod.rs`);
    assert.deepEqual(closedUses(root, 'HEAD', [], EXCEPTIONS, ['libs/rust/gone']).missing, ['libs/rust/gone']);
  });
});

test('the command exits 1 for a closed Rust crate, and the kind of Rust is blocking', () => {
  assert.equal(BLOCKING.rust, true);
  withRepository(({ git, write, run }) => {
    const dir = CLOSED_RUST[0];
    write(`${dir}/src/lib.rs`, 'pub fn f(conversation_id: u64) {}\n');
    git('add', '-A');
    git('commit', '-qm', 'reopened', '--no-verify');
    write('services/elitea-main/internal/b/b.go', 'package b\n');
    git('add', '-A');
    git('commit', '-qm', 'another file', '--no-verify');
    const result = run();
    assert.equal(result.status, 1);
    assert.match(result.stderr, /^::error file=.*lib\.rs,line=1::/m);
  });
});

test('the closed packages exist in the tree', () => {
  assert.ok(CLOSED.length > 0 && CLOSED_RUST.length > 0);
  const { groups, missing } = closedUses(ROOT, 'HEAD');
  assert.deepEqual(missing, []);
  assert.deepEqual(groups, []);
});

/** withRepository gives a throwaway repository with one base commit. */
function withRepository(body) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'numeric-ids-'));
  try {
    const git = (...args) => execFileSync('git', ['-c', 'user.name=t', '-c', 'user.email=t@example.invalid', '-c', 'commit.gpgsign=false', ...args], { cwd: root });
    const write = (file, text) => {
      fs.mkdirSync(path.dirname(path.join(root, file)), { recursive: true });
      fs.writeFileSync(path.join(root, file), text);
    };
    const run = (...args) => spawnSync(process.execPath, [SCRIPT, ...args], { cwd: root, encoding: 'utf8' });
    git('init', '-q', '-b', 'main');
    write(LIST_PATH, '[]\n');
    write(GO, 'package a\n');
    for (const dir of CLOSED) write(`${dir}/handler.go`, 'package closed\n');
    for (const dir of CLOSED_RUST) write(`${dir}/src/lib.rs`, '// closed\n');
    git('add', '-A');
    git('commit', '-qm', 'base', '--no-verify');
    // Without a parent commit nothing can be compared, and that must not pass.
    const alone = run();
    assert.equal(alone.status, 1);
    assert.match(alone.stderr, /nothing was checked/);
    body({ git, write, run });
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
}

const GO_ID = 'package a\n\nfunc f(projectID int64) {}\n';
const PROTO = 'libs/proto/a/v1/a.proto';
const PROTO_ID = 'message A {\n  int64 skill_id = 1;\n}\n';
const NEW_COLUMN = 'CREATE TABLE elitea_x.runs (project_id bigint);\n';

test('a kind that warns prints the annotation and exits 0', () => {
  withRepository(({ git, write, run }) => {
    write(PROTO, PROTO_ID);
    git('add', '-A');
    git('commit', '-qm', 'change', '--no-verify');
    const result = run();
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stderr, /^::warning file=libs\/proto\/a\/v1\/a\.proto,line=2::/m);
    assert.doesNotMatch(result.stderr, /::error/);
  });
});

test('a new plain id in Go fails the command', () => {
  withRepository(({ git, write, run }) => {
    write(GO, GO_ID);
    git('commit', '-qam', 'change', '--no-verify');
    const result = run();
    assert.equal(result.status, 1);
    assert.match(result.stderr, /^::error file=services\/elitea-main\/internal\/a\/a\.go,line=3::/m);
    assert.doesNotMatch(result.stderr, /::warning/);
  });
});

test('a kind that blocks exits 1', () => {
  withRepository(({ git, write, run }) => {
    write(SHARED, NEW_COLUMN);
    git('add', '-A');
    git('commit', '-qm', 'change', '--no-verify');
    const result = run();
    assert.equal(result.status, 1);
    assert.match(result.stderr, /^::error file=services\/elitea-main\/migrations\/shared\/0900_x\.sql,line=1::/m);
    assert.doesNotMatch(result.stderr, /::warning/);
  });
});

test('a warning together with a blocking kind exits 1 and prints both', () => {
  withRepository(({ git, write, run }) => {
    write(PROTO, PROTO_ID);
    write(SHARED, NEW_COLUMN);
    git('add', '-A');
    git('commit', '-qm', 'change', '--no-verify');
    const result = run();
    assert.equal(result.status, 1);
    assert.match(result.stderr, /^::warning file=.*a\.proto,line=2::/m);
    assert.match(result.stderr, /^::error file=.*0900_x\.sql,line=1::/m);
  });
});

test('every kind says whether it blocks, and columns and schema names do', () => {
  assert.deepEqual(Object.keys(BLOCKING).sort(), ['column', 'go', 'openapi', 'proto', 'rust', 'schema', 'ts', 'tsparse']);
  assert.equal(BLOCKING.column, true);
  assert.equal(BLOCKING.schema, true);
  assert.equal(BLOCKING.go, true);
  assert.equal(BLOCKING.ts, true);
  assert.equal(BLOCKING.tsparse, true);
});

test('the command compares the merge commit with its first parent', () => {
  withRepository(({ git, write, run }) => {
    git('checkout', '-qb', 'change');
    write(GO, 'package a\n\nconst s = "p_"\n');
    git('commit', '-qam', 'change', '--no-verify');
    git('checkout', '-q', 'main');
    write('services/elitea-main/internal/b/b.go', 'package b\n\nconst s = "p_"\n');
    git('add', '-A');
    git('commit', '-qm', 'work of another person', '--no-verify');
    git('merge', '-q', '--no-ff', '-m', 'merge', 'change', '--no-verify');

    const failed = run();
    assert.equal(failed.status, 1);
    assert.match(failed.stderr, /::error file=services\/elitea-main\/internal\/a\/a\.go,line=3::/);
    assert.doesNotMatch(failed.stderr, /b\.go/);
    assert.equal(run('--base', 'change').status, 1, 'the work of the other person is new against that branch');

    write(GO, 'package a\n');
    git('commit', '-qam', 'fix', '--no-verify');
    assert.equal(run().status, 0);
  });
});

test('the checked-in list is complete in form', () => {
  const seen = new Set();
  const scopes = new Set(['shared', 'project', 'agentstate']);
  const actions = new Set(['set-empty', 'remove-row', 'remove-element', 'keep-number', 'none']);
  const entries = JSON.parse(fs.readFileSync(path.join(ROOT, LIST_PATH), 'utf8'));
  assert.ok(entries.length > 700);
  for (const entry of entries) {
    const key = [entry.scope, entry.table, entry.column, entry.path ?? ''].join('|');
    assert.ok(!seen.has(key), `twice: ${key}`);
    seen.add(key);
    assert.ok(scopes.has(entry.scope), key);
    assert.ok(entry.object && entry.type, key);
    assert.ok(['moves', 'stays'].includes(entry.decision), key);
    assert.ok(actions.has(entry.on_deleted), key);
    if (entry.decision === 'stays') assert.equal(entry.on_deleted, 'none', key);
  }
});

const WEB = 'apps/elitea-web/src/a.ts';
const parsed = (file, text) => scan(file, text, LISTED).filter((use) => use.kind === 'tsparse' && !use.provisional).map((use) => use.name);

test('Number(), parseInt() and parseFloat() on an id fail in the four TypeScript clients and libs/ts (#4469)', () => {
  const code = 'const a = Number(projectId);\nconst b = parseInt(row.agent_id, 10);\nconst c = Number.parseInt(versionId, 10);\nconst d = parseFloat(toolkitId);\n';
  for (const file of ['apps/elitea-web/src/a.ts', 'apps/elitea-mobile/src/a.ts', 'apps/elitea-cli/src/a.ts', 'extensions/pi-elitea/src/a.ts', 'libs/ts/client-core/src/a/a.ts']) {
    assert.deepEqual(parsed(file, code), ['projectId', 'agent_id', 'versionId', 'toolkitId'], file);
  }
  assert.deepEqual(grows(WEB, '', code), ['tsparse']);
});

test('a guard that reads an id as a number fails, and so does a map over a list of ids', () => {
  const code = 'if (!Number.isInteger(chatId)) return;\nconst ok = Number.isFinite(numericProjectId);\nconst list = skillIds.map(Number);\nconst more = ids.map(Number);\n';
  assert.deepEqual(parsed(WEB, code), ['chatId', 'numericProjectId', 'skillIds']);
});

test('arithmetic on an id and an order check against a number fail', () => {
  const code = 'const next = agentId + 1;\nconst back = 1 - versionId;\nchatId++;\nconst some = projectId > 0;\nconst low = toolkitId <= 1;\n';
  assert.deepEqual(parsed(WEB, code).sort(), ['agentId', 'chatId', 'projectId', 'toolkitId', 'versionId']);
});

test('typeof id === "number" and a positive-number helper on an id fail; a guard that takes text too does not (#4469)', () => {
  const code = [
    "const a = typeof row.version_id === 'number' ? row.version_id : undefined;",
    "const b = asPositiveNumber(settingsBlob.application_id);",
    "const c = readNumber(record['model_project_id']);",
    "const d = positiveInteger(row['project_id'], 9);",
    "const ok = typeof projectId === 'string' || typeof projectId === 'number' ? projectId : undefined;",
    "const user = typeof row.user_id === 'number' ? row.user_id : 0;",
    "const count = readNumber(record['max_tokens']);",
  ].join('\n');
  assert.deepEqual(parsed(WEB, code), ['version_id', 'application_id', 'model_project_id', 'project_id']);
});

test('text, comparison, a user id and another product are not read as an id parsed', () => {
  const code = [
    'const path = `/p/${projectId}/x` + projectId + "/";',
    'const same = projectId === agentId;',
    'const rank = Number(set.has(agentId)) - Number(a.agentId === b);',
    'const user = Number(userId) + messageId + 1;',
    'const other = Number(jiraProjectId);',
    'const t = Number(timeoutSeconds);',
  ].join('\n');
  assert.deepEqual(parsed(WEB, code), []);
});

test('the check reads TypeScript only in the clients and libs/ts, and not tests or comments', () => {
  const code = 'const a = Number(projectId);\n';
  assert.deepEqual(parsed('apps/elitea-docs/src/a.ts', code), []);
  assert.deepEqual(parsed('apps/elitea-web/src/a.test.ts', code), []);
  assert.deepEqual(parsed(WEB, '// Number(projectId)\n/* parseInt(agentId) */\n'), []);
});

test('scanTsParse names the line of the use', () => {
  assert.deepEqual(scanTsParse('const x = 1;\nconst y = Number(skillId);\n').map((use) => use.line), [2]);
});

test('a number type of an id in the TypeScript clients fails (ts is blocking)', () => {
  assert.deepEqual(grows('apps/elitea-mobile/src/a.ts', '', 'export interface A {\n  agentId: number;\n}\n'), ['ts']);
});

test('the objects of epic #4672 are known by name and only warn', () => {
  assert.equal(isObjectID('user_id'), false);
  for (const name of ['user_id', 'userId', 'token_id', 'message_group_id', 'run_id', 'release_id', 'bucket_id', 'signal_id']) {
    assert.equal(isProvisionalObjectID(name), true, name);
  }
  // A name that is blocking already is not provisional, and so are the other products and the listing versions.
  assert.equal(isProvisionalObjectID('project_id'), false);
  assert.equal(isProvisionalObjectID('jira_user_id'), false);
  assert.equal(isProvisionalObjectID('listing_version_id'), false);
  assert.equal(isProvisionalObjectID('object_id'), false);

  assert.deepEqual(names(GO, 'func f(userID int64) {}\n'), []);
  assert.deepEqual(provisionalNames(GO, 'func f(userID int64, projectID int64) {}\n'), ['userID']);
  assert.deepEqual(provisionalNames('services/elitea-main/internal/a/a.rs', 'fn f(token_id: i64) {}\n'), ['token_id']);
  assert.deepEqual(provisionalNames('apps/elitea-web/src/a.ts', 'type A = { userId: number };\n'), ['userId']);

  // A new use grows a group that warns: it does not fail the pull request.
  const [group] = compare([{ file: GO, base: '', head: 'func f(userID int64) {}\n' }]);
  assert.equal(group.provisional, true);
  assert.match(render([group]), /^warning, go \(an object of epic #4672, warning only for now\)/);
  assert.deepEqual(grows(GO, '', 'func f(userID int64) {}\n'), []);
  // An old use and a new one in the same file are two groups; only the old one fails.
  const both = compare([{ file: GO, base: '', head: 'func f(userID, projectID int64) {}\n' }]);
  assert.deepEqual(both.map((g) => [g.kind, g.provisional]).sort(), [['go', false], ['go', true]]);
});

test('a new column of a kind of epic #4672 keeps the rule of the list, and the closed packages do not fail on a provisional name', () => {
  assert.deepEqual(scan(SHARED, 'CREATE TABLE elitea_x.t (id bigserial, user_id integer);\n', LISTED).map((use) => use.name), ['user_id']);
  const root = ROOT;
  const { groups } = closedUses(root, execFileSync('git', ['rev-parse', 'HEAD'], { cwd: root }).toString().trim());
  assert.deepEqual(groups.filter((g) => g.added.some((use) => use.provisional)), []);
});
