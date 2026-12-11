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
  FIXTURE_SERVICE,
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

// ADR-0058 E8.16b (#2689) and E8.16c (#2690): the gateway, workers and
// sandbox, security signals and connection budget dashboards.

const REPO = path.resolve(DASHBOARDS, '../../../../..');
const exprsOf = (file) => queriesOf(JSON.parse(fs.readFileSync(path.join(DASHBOARDS, file), 'utf8')), file).queries;

/** The label values of one family's samples in a fixture. */
function fixtureValues(file, family, label) {
  const { samples } = parseExposition(fs.readFileSync(path.join(FIXTURES, file), 'utf8'));
  const re = new RegExp(`${label}="([^"]*)"`);
  return [...new Set(samples.filter((s) => s.name === family).map((s) => re.exec(s.labels)?.[1]).filter((v) => v !== undefined))].sort();
}

/** The gateway's closed refusal reasons, read from its Go source (RefusalReasons; Other is "other"). */
function gatewayRefusalReasons(src) {
  const block = /RefusalReasons = \[\]string\{([^}]*)\}/s.exec(src);
  assert.ok(block, 'RefusalReasons is not a []string literal in internal/metrics/gateway.go');
  return block[1]
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
    .map((s) => (s === 'Other' ? 'other' : JSON.parse(s)))
    .sort();
}

/** The label names of the outermost `by (...)` of an expression (for a sum by / max by panel). */
function byLabels(expr) {
  return [...expr.matchAll(/\bby\s*\(([^)]*)\)/g)].flatMap((m) => m[1].split(',').map((s) => s.trim()).filter(Boolean));
}

/** The problems of a dashboard's severity panels: each query over the signal counter that reads severity must also group by confidence. */
function severityWithoutConfidence(queries) {
  return queries
    .filter((q) => /elitea_security_signals_total/.test(q.expr) && (/\bseverity\b/.test(q.expr)))
    .filter((q) => !byLabels(q.expr).includes('confidence'))
    .map((q) => `${q.name}: reads severity without grouping by confidence`);
}

test('the refusal-by-reason panel charts exactly the gateway\'s closed reason set', () => {
  const reasons = gatewayRefusalReasons(fs.readFileSync(path.join(REPO, 'services/elitea-llm-gateway/internal/metrics/gateway.go'), 'utf8'));
  assert.deepEqual(reasons, ['budget_exceeded', 'guardrail_blocked', 'guardrail_unavailable', 'identity_refused', 'loop_breaker', 'model_not_allowed', 'other', 'rate_limited']);
  assert.deepEqual(fixtureValues('gateway.prom', 'gateway_refusals_total', 'reason'), reasons, 'gateway.prom records every reason of the closed set, and no other');
  const panel = exprsOf('llm-gateway.json').filter((q) => /gateway_refusals_total/.test(q.expr));
  assert.equal(panel.length, 1, 'one refusal query');
  // Grouped by reason and nothing else, with no matcher on it: the legend
  // values are the label's values, which the gateway keeps to the closed set.
  assert.deepEqual(byLabels(panel[0].expr), ['reason']);
  assert.doesNotMatch(panel[0].expr, /reason\s*[!=]~?/, 'no reason matcher narrows the legend');
});

test('gatewayRefusalReasons reads the Go list', () => {
  assert.deepEqual(gatewayRefusalReasons('RefusalReasons = []string{\n\t"b", "a",\n\tOther,\n}'), ['a', 'b', 'other']);
});

test('every severity panel of the security dashboard groups by confidence', () => {
  const queries = exprsOf('security-signals.json');
  assert.ok(queries.filter((q) => /severity/.test(q.expr)).length >= 2, 'the severity panels are there');
  assert.deepEqual(severityWithoutConfidence(queries), []);
  for (const f of ['platform-overview.json', 'llm-gateway.json', 'workers-and-sandbox.json', 'nats-postgres-budgets.json']) {
    assert.deepEqual(severityWithoutConfidence(exprsOf(f)), [], f);
  }
});

test('a severity panel without confidence fails the check', () => {
  assert.deepEqual(
    severityWithoutConfidence([
      { name: 'a', expr: 'sum by (severity) (rate(elitea_security_signals_total[5m]))' },
      { name: 'b', expr: 'sum by (type) (rate(elitea_security_signals_total{severity="high"}[5m]))' },
      { name: 'c', expr: 'sum by (severity, confidence) (rate(elitea_security_signals_total[5m]))' },
      { name: 'd', expr: 'sum by (type) (rate(elitea_security_signals_total[5m]))' },
    ]),
    ['a: reads severity without grouping by confidence', 'b: reads severity without grouping by confidence'],
  );
});

test('the LLM gateway dashboard charts requests, errors, latency, tokens, refusals and guardrails by provider and model', () => {
  const exprs = exprsOf('llm-gateway.json').map((q) => q.expr).join('\n');
  assert.match(exprs, /sum by \(provider, outcome\) \(rate\(gateway_provider_requests_total/, 'requests by provider');
  assert.match(exprs, /topk\(10, sum by \(provider, model\) \(rate\(gateway_model_requests_total/, 'requests by model, topk');
  assert.match(exprs, /topk\(10, sum by \(provider, model, status_class\) \(rate\(gateway_model_requests_total\{status_class=~"4xx\|5xx"/, 'errors by model');
  assert.match(exprs, /histogram_quantile\(0\.95, sum by \(le, provider\) \(rate\(gateway_provider_request_duration_seconds_bucket/, 'latency by provider');
  // E8.16d (#3483): latency by model, the 10 slowest by p95.
  assert.match(exprs, /topk\(10, histogram_quantile\(0\.95, sum by \(le, provider, model\) \(rate\(gateway_model_request_duration_seconds_bucket[^\n]*\) >= 0\)/, 'latency by model, idle pairs (NaN) left out');
  assert.match(exprs, /topk\(10, sum by \(provider, model, kind\) \(rate\(gateway_tokens_total/, 'tokens by model');
  assert.match(exprs, /sum by \(reason\) \(rate\(gateway_refusals_total/, 'refusals');
  assert.match(exprs, /gateway_guardrail_duration_seconds_bucket/, 'guardrail latency');
  for (const q of exprsOf('llm-gateway.json').filter((x) => /\bmodel\b/.test(x.expr))) assert.match(q.expr, /^topk\(/, `${q.name} bounds the model series with topk`);
});

test('the workers and sandbox dashboard charts the queue, claims, runs, tools, sandbox starts and the supervisor', () => {
  const exprs = exprsOf('workers-and-sandbox.json').map((q) => q.expr).join('\n');
  for (const m of [
    'nats_consumer_num_pending',
    'elitea_worker_command_queue_wait_seconds_bucket',
    'elitea_worker_commands_claimed_total',
    'elitea_worker_run_duration_seconds_bucket',
    'elitea_worker_run_duration_seconds_count',
    'elitea_worker_tool_calls_total',
    'elitea_worker_sandbox_starts_total',
    'elitea_worker_sandbox_failures_total',
    'elitea_sandbox_supervisor_active_sandboxes',
    'elitea_sandbox_supervisor_queued_sandboxes',
    'elitea_sandbox_supervisor_requests_total',
    'elitea_sandbox_supervisor_start_duration_seconds_bucket',
    'elitea_sandbox_supervisor_start_failures_total',
    'elitea_sandbox_supervisor_start_time_seconds',
  ]) assert.match(exprs, new RegExp(`\\b${m}\\b`), m);
  // E8.16e (#3484): the wait to claim is by route.
  assert.match(exprs, /sum by \(le, route\) \(rate\(elitea_worker_command_queue_wait_seconds_bucket[^\n]*\)\)\) >= 0/, 'wait to claim by route, idle routes (NaN) left out');
});

test('the security dashboard charts signals, drops, lag, reconciled, the audit export, breaker trips and suspensions, and links the agent runs dashboard', () => {
  const d = JSON.parse(fs.readFileSync(path.join(DASHBOARDS, 'security-signals.json'), 'utf8'));
  const exprs = queriesOf(d, 'security-signals.json').queries.map((q) => q.expr).join('\n');
  for (const m of [
    'elitea_security_signals_total',
    'elitea_security_signals_dropped_total',
    'elitea_security_signal_ingest_lag_seconds',
    'elitea_security_signals_reconciled_total',
    'gateway_security_signal_publish_failed_total',
    'elitea_audit_export_delivered_total',
    'elitea_audit_export_failed_total',
    'elitea_audit_export_dead_lettered_total',
    'elitea_breaker_trips_total',
    'elitea_safety_suspensions_active',
  ]) assert.match(exprs, new RegExp(`\\b${m}\\b`), m);
  assert.match(exprs, /sum by \(category\)/, 'by category');
  // The agent runs dashboard charts the export lag and backlog: linked, not copied.
  assert.doesNotMatch(exprs, /elitea_audit_export_(lag_seconds|backlog)\b/);
  assert.ok(d.links.some((l) => l.url === 'd/elitea-agent-runs'), 'links the agent runs dashboard');
  const agentRuns = JSON.parse(fs.readFileSync(path.join(DASHBOARDS, 'agent-runs.json'), 'utf8'));
  assert.equal(agentRuns.uid, 'elitea-agent-runs', 'the linked uid is the agent runs dashboard\'s');
});

test('the budgets dashboard compares pools and streams with their configured maxima, never a hard-coded number', () => {
  const d = JSON.parse(fs.readFileSync(path.join(DASHBOARDS, 'nats-postgres-budgets.json'), 'utf8'));
  const queries = queriesOf(d, 'nats-postgres-budgets.json').queries;
  const exprs = queries.map((q) => q.expr).join('\n');
  for (const m of ['db_pool_acquired_connections', 'db_pool_idle_connections', 'db_pool_max_connections', 'db_pool_total_connections', 'db_pool_acquire_waits_total', 'db_pool_acquire_wait_seconds_total', 'db_pool_canceled_acquires_total', 'nats_varz_connections', 'nats_varz_max_connections', 'nats_stream_total_bytes', 'nats_stream_limit_bytes', 'nats_stream_total_messages']) {
    assert.match(exprs, new RegExp(`\\b${m}\\b`), m);
  }
  assert.match(exprs, /sum by \(pool\)/, 'per pool');
  // Decimal, not octal: PromQL reads 0575 as 377, so the value gets a .0 suffix; empty reads as 0.0.
  assert.match(exprs, /vector\(0\$\{pg_connection_budget:raw\}\.0\) > 0/, 'the budget comes from the variable');
  const v = d.templating.list.find((x) => x.name === 'pg_connection_budget');
  assert.equal(v?.type, 'textbox');
  assert.match(v.description, /postgresql\.maxConnections/);
  // No number but 0 and the quantile/topk constants sits in a query as a limit.
  for (const q of queries) {
    const literals = (q.expr.replace(/\[[^\]]*\]/g, '').match(/(?<![\w.$])\d+(?:\.\d+)?(?![\w.])/g) ?? []).filter((n) => !['0', '1', '10', '0.5', '0.95', '0.99'].includes(n));
    assert.deepEqual(literals, [], `${q.name} holds no hard-coded limit`);
  }
});

test('each fixture file names a service the query test knows', () => {
  for (const f of fs.readdirSync(FIXTURES).filter((n) => n.endsWith('.prom'))) assert.ok(f in FIXTURE_SERVICE, f);
  for (const f of ['supervisor.prom', 'scheduler.prom', 'nats.prom']) assert.ok(fs.existsSync(path.join(FIXTURES, f)), f);
});
