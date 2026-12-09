// Tests of scripts/ci/dashboard-lint.mjs (ADR-0058 E8.16a, #2454).
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { DASHBOARDS, lint, lintDir } from './dashboard-lint.mjs';

const ds = { type: 'prometheus', uid: '${datasource}' };
const good = () => ({
  uid: 'x',
  title: 'X',
  schemaVersion: 39,
  templating: { list: [{ name: 'datasource', type: 'datasource', query: 'prometheus' }] },
  annotations: { list: [{ builtIn: 1, datasource: { type: 'grafana', uid: '-- Grafana --' } }] },
  panels: [
    { type: 'row', id: 1, title: 'Row', panels: [{ type: 'timeseries', id: 3, title: 'Nested', datasource: ds, targets: [{ refId: 'A', datasource: ds, expr: 'up' }] }] },
    { type: 'timeseries', id: 2, title: 'A', datasource: ds, targets: [{ refId: 'A', datasource: { type: 'prometheus', uid: '$datasource' }, expr: 'up' }] },
  ],
});

test('every dashboard the chart ships passes the lint', () => {
  const { problems, files } = lintDir(DASHBOARDS);
  assert.deepEqual(problems, []);
  assert.ok(files.includes('agent-runs.json') && files.includes('platform-overview.json'), `files: ${files}`);
});

test('a well-formed dashboard passes, with ${var} and $var uids and the built-in annotation source', () => {
  assert.deepEqual(lint('x.json', JSON.stringify(good())), []);
});

test('invalid JSON and a non-object fail', () => {
  assert.match(lint('x.json', '{"uid": ')[0], /^x\.json: not valid JSON/);
  assert.deepEqual(lint('x.json', '[]'), ['x.json: the document is not a JSON object']);
});

test('a missing schemaVersion, uid, title or panels fails', () => {
  const d = good();
  delete d.schemaVersion;
  delete d.uid;
  d.title = '';
  d.panels = [];
  assert.deepEqual(lint('x.json', JSON.stringify(d)), [
    'x.json: schemaVersion is not set',
    'x.json: uid is not set',
    'x.json: title is not set',
    'x.json: no panels',
  ]);
});

test('a panel id used twice fails, also inside a row', () => {
  const d = good();
  d.panels[0].panels[0].id = 2;
  assert.deepEqual(lint('x.json', JSON.stringify(d)), ['x.json: panel id 2 is used by "Nested" and "A"']);
  const e = good();
  delete e.panels[1].id;
  assert.deepEqual(lint('x.json', JSON.stringify(e)), ['x.json: panel "A" has no integer id']);
});

test('no datasource variable fails, and so does every uid then', () => {
  const d = good();
  d.templating.list = [];
  const got = lint('x.json', JSON.stringify(d));
  assert.equal(got[0], 'x.json: no template variable of type datasource');
  assert.ok(got.length > 1 && got.slice(1).every((p) => p.includes('hard-coded uid')), got.join('\n'));
});

test('a hard-coded data source uid fails, in a panel, a target or a variable', () => {
  const d = good();
  d.panels[1].datasource = { type: 'prometheus', uid: 'P1809F7CD0C75ACF3' };
  d.panels[0].panels[0].targets[0].datasource = { type: 'prometheus', uid: '${other}' };
  d.templating.list.push({ name: 'q', type: 'query', datasource: { type: 'prometheus', uid: 'abc' }, query: 'label_values(up, job)' });
  const got = lint('x.json', JSON.stringify(d));
  assert.equal(got.length, 3, got.join('\n'));
  assert.match(got.join('\n'), /\$\.panels\[1\]\.datasource has the hard-coded uid "P1809F7CD0C75ACF3"/);
  assert.match(got.join('\n'), /\$\.panels\[0\]\.panels\[0\]\.targets\[0\]\.datasource has the hard-coded uid "\$\{other\}"/);
  assert.match(got.join('\n'), /\$\.templating\.list\[1\]\.datasource has the hard-coded uid "abc"/);
});

test('a directory with no dashboard fails rather than passes', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'dashboard-lint-'));
  try {
    assert.match(lintDir(dir).problems[0], /holds no dashboard/);
    fs.writeFileSync(path.join(dir, 'a.json'), JSON.stringify(good()));
    assert.deepEqual(lintDir(dir).problems, []);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
