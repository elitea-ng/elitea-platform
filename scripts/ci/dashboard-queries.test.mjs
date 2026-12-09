// Tests of scripts/ci/dashboard-queries.mjs (ADR-0058 E8.16a, #2454).
//
// The promtool cases run where a promtool binary answers (PROMTOOL, default
// promtool on PATH). CI sets DASHBOARD_QUERIES_REQUIRE_PROMTOOL=1, so there
// a missing promtool fails these cases instead of skipping them.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import {
  check,
  DASHBOARDS,
  FIXTURES,
  havePromtool,
  inputSeries,
  loadFixtures,
  parseExposition,
  queriesOf,
  substitute,
  withMatcher,
} from './dashboard-queries.mjs';

const PROMTOOL = process.env.PROMTOOL || 'promtool';
const REQUIRE = process.env.DASHBOARD_QUERIES_REQUIRE_PROMTOOL === '1';
const HAVE = havePromtool(PROMTOOL);
const promtoolCase = HAVE || REQUIRE ? {} : { skip: `${PROMTOOL} is not available (set PROMTOOL)` };

const ds = { type: 'prometheus', uid: '${datasource}' };
function dashboard(exprs) {
  return {
    uid: 't',
    title: 'T',
    schemaVersion: 39,
    templating: { list: [{ name: 'datasource', type: 'datasource', query: 'prometheus' }] },
    panels: exprs.map((expr, i) => ({ type: 'timeseries', id: i + 1, title: `P${i + 1}`, datasource: ds, targets: [{ refId: 'A', datasource: ds, expr }] })),
  };
}
function withDashboards(exprs, fn) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'dashboard-queries-test-'));
  try {
    fs.writeFileSync(path.join(dir, 't.json'), JSON.stringify(dashboard(exprs)));
    return fn(dir);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

test('substitute replaces the known Grafana variables and reports an unknown one', () => {
  assert.deepEqual(substitute('rate(x{namespace=~"$namespace",job=~"${job}"}[$__rate_interval]) offset [[__interval]]'), {
    expr: 'rate(x{namespace=~".*",job=~".*"}[5m]) offset 1m',
    unknown: [],
  });
  assert.deepEqual(substitute('rate(x{pod=~"${pod:regex}"}[$__rate_interval])').unknown, ['pod']);
});

test('withMatcher adds the label matcher of label_values', () => {
  assert.equal(withMatcher('up', 'job!=""'), 'up{job!=""}');
  assert.equal(withMatcher('up{}', 'job!=""'), 'up{job!=""}');
  assert.equal(withMatcher('up{a="b"}', 'job!=""'), 'up{a="b",job!=""}');
  assert.equal(withMatcher('up{a="b",}', 'job!=""'), 'up{a="b",job!=""}');
});

test('parseExposition reads families and samples, braces in label values included', () => {
  const got = parseExposition('# HELP x y\n# TYPE x_total counter\nx_total{r="/a/{id}"} 3\n# TYPE h histogram\nh_bucket{le="1"} 2\nh_count 2\nstray 1\n');
  assert.deepEqual([...got.families], [['x_total', 'counter'], ['h', 'histogram']]);
  assert.deepEqual(got.samples.map((s) => [s.name, s.labels, s.value, s.family]), [
    ['x_total', '{r="/a/{id}"}', 3, 'x_total'],
    ['h_bucket', '{le="1"}', 2, 'h'],
    ['h_count', '', 2, 'h'],
    ['stray', '', 1, undefined],
  ]);
  assert.deepEqual(got.problems, ['line 7: stray belongs to no # TYPE family']);
});

test('the recorded fixtures hold only families their service exports, with its type and labels', () => {
  const { samples, problems } = loadFixtures(FIXTURES);
  assert.deepEqual(problems, []);
  assert.ok(samples.length > 50, `only ${samples.length} samples`);
});

test('a fixture family the service does not export, or of another type, fails', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'dashboard-fixtures-'));
  try {
    fs.writeFileSync(path.join(dir, 'main.prom'), '# TYPE elitea_invented_total counter\nelitea_invented_total 1\n# TYPE http_server_requests_total gauge\nhttp_server_requests_total 1\n');
    fs.writeFileSync(path.join(dir, 'worker.prom'), '# TYPE elitea_worker_run_duration_seconds histogram\nelitea_worker_run_duration_seconds_count{kind="x"} 1\n');
    fs.writeFileSync(path.join(dir, 'other.prom'), '');
    assert.deepEqual(loadFixtures(dir).problems, [
      'main.prom: elitea_invented_total is not a family main exports',
      "main.prom: http_server_requests_total is a gauge here and a counter in main's list",
      'other.prom: no service is named for this fixture (FIXTURE_SERVICE in scripts/ci/dashboard-queries.mjs)',
      'worker.prom: elitea_worker_run_duration_seconds_count{kind="x"} has the labels [kind], worker serves [outcome]',
    ]);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('inputSeries makes counters grow by their value per minute and keeps gauges', () => {
  assert.deepEqual(inputSeries([{ name: 'c_total', labels: '{a="b"}', value: 5, type: 'counter' }, { name: 'g', labels: '', value: 2, type: 'gauge' }]), [
    { series: 'c_total{a="b"}', values: '0+5x90' },
    { series: 'g', values: '2x90' },
  ]);
});

test('queriesOf reads every Prometheus target and query variable, and refuses an untestable variable', () => {
  const d = dashboard(['up']);
  d.panels.push({ type: 'table', id: 9, title: 'SQL', datasource: { type: 'grafana-postgresql-datasource', uid: '${pg}' }, targets: [{ refId: 'A', rawSql: 'SELECT 1' }] });
  d.templating.list.push({ name: 'job', type: 'query', query: 'label_values(up{a="b"}, job)' }, { name: 'q', type: 'query', query: { query: 'query_result(sum(up))' } }, { name: 'bad', type: 'query', query: 'metrics(up)' });
  const { queries, problems } = queriesOf(d, 't.json');
  assert.deepEqual(queries.map((q) => q.expr), ['up', 'up{a="b",job!=""}', 'sum(up)']);
  assert.equal(problems.length, 1);
  assert.match(problems[0], /variable bad: the query "metrics\(up\)" is not label_values/);
});

test('the platform overview has its five panels: availability, latency, sign-in, time to first token, run outcomes', () => {
  const d = JSON.parse(fs.readFileSync(path.join(DASHBOARDS, 'platform-overview.json'), 'utf8'));
  const exprs = queriesOf(d, 'platform-overview.json').queries.map((q) => q.expr).join('\n');
  assert.match(exprs, /http_server_requests_total\{http_status_code=~"5\.\."/, 'availability');
  assert.match(exprs, /histogram_quantile\(0\.95, sum by \(le\) \(rate\(http_server_request_duration_seconds_bucket/, 'latency');
  assert.match(exprs, /elitea_security_signals_total\{type=~"access\.authn_failed\|access\.authn_throttled"/, 'sign-in');
  assert.match(exprs, /gateway_first_token_seconds_bucket/, 'time to first token');
  assert.match(exprs, /elitea_worker_run_duration_seconds_count/, 'run outcomes');
});

test('every shipped dashboard query reads recorded series and returns a result', promtoolCase, () => {
  const { problems, checked, evaluated } = check({ promtool: PROMTOOL, requirePromtool: REQUIRE });
  assert.deepEqual(problems, []);
  assert.ok(checked >= 9, `only ${checked} queries checked`);
  assert.equal(evaluated, true);
});

test('a panel over a made-up metric fails, naming it, without promtool', () => {
  withDashboards(['sum(rate(elitea_made_up_total[$__rate_interval]))'], (dir) => {
    const { problems } = check({ dashboards: dir, promtool: '/nonexistent/promtool', requirePromtool: false });
    assert.equal(problems.length, 1, problems.join('\n'));
    assert.match(problems[0], /t\.json: panel "P1" target A: reads elitea_made_up_total, which no fixture under deploy\/helm\/tests\/fixtures\/dashboards records/);
  });
});

test('a panel with an unknown Grafana variable fails', () => {
  withDashboards(['sum(rate(http_server_requests_total{pod=~"$pod"}[5m]))'], (dir) => {
    const { problems } = check({ dashboards: dir, promtool: '/nonexistent/promtool', requirePromtool: false });
    assert.deepEqual(problems, ['t.json: panel "P1" target A: the Grafana variable $pod has no test value (VARIABLES in scripts/ci/dashboard-queries.mjs)']);
  });
});

test('a panel that returns nothing on the fixtures fails', promtoolCase, () => {
  withDashboards(['sum(rate(http_server_requests_total[$__rate_interval]))', 'sum by (outcome) (rate(elitea_worker_run_duration_seconds_count{outcome="no_such_outcome"}[$__rate_interval]))'], (dir) => {
    const { problems, evaluated } = check({ dashboards: dir, promtool: PROMTOOL, requirePromtool: REQUIRE });
    assert.equal(evaluated, true);
    assert.equal(problems.length, 1, problems.join('\n'));
    assert.match(problems[0], /^t\.json: panel "P2" target A: returns nothing on the fixtures/);
  });
});

test('a missing promtool fails when it is required, and is reported as not evaluated otherwise', () => {
  withDashboards(['sum(rate(http_server_requests_total[5m]))'], (dir) => {
    assert.deepEqual(check({ dashboards: dir, promtool: '/nonexistent/promtool', requirePromtool: true }).problems, [
      'DASHBOARD_QUERIES_REQUIRE_PROMTOOL=1 and /nonexistent/promtool is not available',
    ]);
    const off = check({ dashboards: dir, promtool: '/nonexistent/promtool', requirePromtool: false });
    assert.deepEqual(off.problems, []);
    assert.equal(off.evaluated, false);
  });
});
