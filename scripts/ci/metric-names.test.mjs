// Tests of scripts/ci/metric-names.mjs: the names a PromQL expression reads,
// and the names the services export (ADR-0058 E8.16a #2454, E8.17 #2455).
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { exportedFamilies, gatewaySourceNames, metricNames, parseNameList, sampleNames, unknownMetrics } from './metric-names.mjs';

const SCRIPT = fileURLToPath(new URL('./metric-names.mjs', import.meta.url));

test('metricNames reads the metrics and leaves out functions, keywords, labels, strings and durations', () => {
  const expr = `histogram_quantile(0.95, sum by (le) (rate(http_server_request_duration_seconds_bucket{http_route!~".*(events|stream).*",le!="x"}[5m])))
    / on (job) group_left (instance) (up offset 10m) > bool 1e9
    or label_replace(sum without (pod) (increase(elitea_breaker_trips_total[1h] offset 5m)), "counter", "fake_metric_in_string", "", "")
    unless avg_over_time(sum (rate(gateway_requests_total[10m]))[1d:10m]) and {__name__="nats_stream_last_seq"} or vector(0) - time()`;
  assert.deepEqual([...metricNames(expr)].sort(), [
    'elitea_breaker_trips_total',
    'gateway_requests_total',
    'http_server_request_duration_seconds_bucket',
    'nats_stream_last_seq',
    'up',
  ]);
});

test('metricNames reads a bare metric and one with matchers, and no metric of a constant', () => {
  assert.deepEqual([...metricNames('foo_total')], ['foo_total']);
  assert.deepEqual([...metricNames('max by (stream_name) (nats_consumer_num_pending{stream_name=~"A|B"}) > 100')], ['nats_consumer_num_pending']);
  assert.deepEqual([...metricNames('vector(1) > bool 0.5 or vector(NaN) + Inf')], []);
});

test('exportedFamilies reads Main, the worker, the gateway and the external families', () => {
  const f = exportedFamilies();
  assert.equal(f.get('http_server_requests_total')?.get('main')?.type, 'counter');
  assert.equal(f.get('http_server_request_duration_seconds')?.get('main')?.type, 'histogram');
  assert.equal(f.get('elitea_security_signals_total')?.get('main')?.type, 'counter');
  assert.deepEqual(f.get('elitea_worker_run_duration_seconds')?.get('worker'), { type: 'histogram', labels: ['outcome'] });
  assert.deepEqual(f.get('elitea_worker_command_queue_wait_seconds')?.get('worker'), { type: 'histogram', labels: ['route'] });
  for (const g of ['gateway_requests_total', 'gateway_provider_requests_total', 'gateway_first_token_seconds', 'gateway_llm_sse_active_connections']) {
    assert.ok(f.get(g)?.has('gateway'), `the gateway serves ${g}`);
  }
  assert.ok(f.get('db_pool_total_connections')?.has('main') && f.get('db_pool_total_connections')?.has('worker'), 'a name two services serve keeps both');
  assert.equal(f.get('certmanager_certificate_expiration_timestamp_seconds')?.get('external')?.type, 'gauge');
  assert.equal(f.get('gateway_first_token_seconds')?.get('gateway')?.type, 'histogram');
  assert.equal(f.get('up')?.get('external')?.type, 'gauge');
  // E8.16b, E8.16c: the supervisor's and the scheduler's lists, the gateway's
  // pool constants, the NATS exporter's varz and stream limit families.
  assert.deepEqual(f.get('elitea_sandbox_supervisor_start_failures_total')?.get('supervisor'), { type: 'counter', labels: ['profile', 'reason'] });
  assert.deepEqual(f.get('elitea_sandbox_supervisor_queued_sandboxes')?.get('supervisor'), { type: 'gauge', labels: ['profile'] });
  assert.equal(f.get('gateway_model_request_duration_seconds')?.get('gateway')?.type, 'histogram');
  assert.equal(f.get('budget_writeback_num_ack_pending')?.get('scheduler')?.type, 'gauge');
  assert.ok(f.get('db_pool_max_connections')?.has('scheduler') && f.get('db_pool_max_connections')?.has('gateway'), 'the scheduler and the gateway serve the pool families');
  for (const n of ['nats_varz_connections', 'nats_varz_max_connections', 'nats_stream_limit_bytes']) assert.equal(f.get(n)?.get('external')?.type, 'gauge', n);
});

test('gatewaySourceNames reads families and metric constants, not other gateway_ strings', () => {
  const src = [
    'var fams = []Family{{',
    '\t\tName: "gateway_requests_total", Kind: "counter",',
    '}}',
    'const metricRateLimitRules = "gateway_rate_limit_rules"',
    '\tmetricPoolMax = "db_pool_max_connections"',
    'name := "db_pool_not_a_constant"',
    'const (',
    '\tMetricRealtimeTurnsBilled = "gateway_realtime_turns_billed_total"',
    ')',
    'if origin == "gateway_origin" {',
    '\tlog.Info("x", "gateway_signing", true)',
    '\tkey := "gateway_key"',
    '}',
  ].join('\n');
  assert.deepEqual(Object.fromEntries(gatewaySourceNames(src)), {
    gateway_requests_total: { type: 'counter' },
    gateway_rate_limit_rules: { type: undefined },
    gateway_realtime_turns_billed_total: { type: undefined },
    db_pool_max_connections: { type: undefined },
  });
});

test('sampleNames expands a histogram and keeps a counter as it is', () => {
  const names = sampleNames(new Map([
    ['a_seconds', new Map([['main', { type: 'histogram' }]])],
    ['b_total', new Map([['main', { type: 'counter' }]])],
  ]));
  assert.deepEqual([...names].sort(), ['a_seconds_bucket', 'a_seconds_count', 'a_seconds_sum', 'b_total']);
});

test('parseNameList reads both list shapes', () => {
  const got = parseNameList('# c\nx_total counter\ny_seconds histogram outcome,kind\nz gauge -\n');
  assert.deepEqual(Object.fromEntries(got), {
    x_total: { type: 'counter', labels: undefined },
    y_seconds: { type: 'histogram', labels: ['kind', 'outcome'] },
    z: { type: 'gauge', labels: [] },
  });
});

test('unknownMetrics names a made-up metric and passes exported ones', () => {
  const f = exportedFamilies();
  assert.deepEqual(unknownMetrics([{ name: 'ok', expr: 'sum(rate(http_server_requests_total[5m]))' }], f), []);
  assert.deepEqual(unknownMetrics([{ name: 'A', expr: 'sum(rate(elitea_made_up_total[5m])) / sum(rate(http_server_requests_total[5m]))' }], f), [
    'A: reads elitea_made_up_total, which no service exports (scripts/ci/metric-names.mjs)',
  ]);
});

test('the CLI fails on an unknown metric and on an empty list, and passes exported ones', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'metric-names-'));
  try {
    const run = (entries) => {
      fs.writeFileSync(path.join(dir, 'e.json'), JSON.stringify(entries));
      return spawnSync(process.execPath, [SCRIPT, path.join(dir, 'e.json')], { encoding: 'utf8' });
    };
    assert.equal(run([{ name: 'ok', expr: 'gateway_requests_total' }]).status, 0);
    const bad = run([{ name: 'bad', expr: 'invented_total' }]);
    assert.equal(bad.status, 1);
    assert.match(bad.stdout, /bad: reads invented_total/);
    assert.equal(run([]).status, 1);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
