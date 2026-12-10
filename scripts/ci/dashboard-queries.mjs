#!/usr/bin/env node
// The query test of the Grafana dashboards the chart ships (ADR-0058 E8.16a,
// #2454): every Prometheus panel query and template-variable query of each
// dashboard under deploy/helm/elitea/files/dashboards/ (but agent-runs.json,
// which render-agent-dashboard.sh tests) is evaluated against recorded series
// and must return a result.
//
// The recorded series are the scrape fixtures under
// deploy/helm/tests/fixtures/dashboards/, one Prometheus text file per
// service (main.prom, gateway.prom, worker.prom, supervisor.prom,
// scheduler.prom, nats.prom). Every family in a fixture must be one that
// service exports (scripts/ci/metric-names.mjs: Main's and the scheduler's
// metrics-names.txt, the worker's and the sandbox supervisor's family lists,
// the gateway's Go sources; the NATS exporter's families are its EXTERNAL
// list), with the same type (and, for the worker and the supervisor, the
// same label names).
//
// Each query:
//   1. Grafana variables are replaced from VARIABLES below; an unknown
//      variable fails (a typo would otherwise reach promtool as a parse error
//      or, worse, as a valid regex that matches nothing).
//   2. Every metric it reads must be a sample name of a fixture: a panel
//      over a made-up or renamed metric fails here, by name.
//   3. promtool test rules evaluates `(count(<query>) > bool 0) or vector(0)`
//      at 60m over series built from the fixtures (a counter's value is its
//      increase per minute, a gauge keeps its value) and expects 1: a panel
//      that returns nothing on the fixtures fails.
//
// PROMTOOL names the binary (default: promtool on PATH). CI sets
// DASHBOARD_QUERIES_REQUIRE_PROMTOOL=1 so a missing promtool fails; without
// it steps 1 and 2 still run and step 3 is reported as skipped.
//
//   node scripts/ci/dashboard-queries.mjs [dashboards-dir] [fixtures-dir]
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';
import { exportedFamilies, metricNames } from './metric-names.mjs';
import { panelsOf } from './dashboard-lint.mjs';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
export const DASHBOARDS = path.join(ROOT, 'deploy/helm/elitea/files/dashboards');
export const FIXTURES = path.join(ROOT, 'deploy/helm/tests/fixtures/dashboards');
/** Dashboards with a test of their own. */
export const SKIPPED = new Set(['agent-runs.json']);
/** The service each fixture is a scrape of. */
export const FIXTURE_SERVICE = {
  'main.prom': 'main',
  'gateway.prom': 'gateway',
  'worker.prom': 'worker',
  'supervisor.prom': 'supervisor',
  'scheduler.prom': 'scheduler',
  'nats.prom': 'external',
};

/** The fixed values Grafana variables take in the test. */
export const VARIABLES = {
  __rate_interval: '5m',
  __interval: '1m',
  __range: '1h',
  __range_s: '3600',
  namespace: '.*',
  job: '.*',
  // nats-postgres-budgets.json: postgresql.maxConnections minus
  // reservedConnections, typed in by the operator (the chart's defaults).
  pg_connection_budget: '575',
};

/** Replaces Grafana variables ($x, ${x}, ${x:fmt}, [[x]]); unknown ones are reported. */
export function substitute(expr) {
  const unknown = new Set();
  const value = (name) => {
    if (Object.hasOwn(VARIABLES, name)) return VARIABLES[name];
    unknown.add(name);
    return name;
  };
  const out = expr
    .replace(/\$\{([A-Za-z_][A-Za-z0-9_]*)(?::[^}]*)?\}/g, (_, n) => value(n))
    .replace(/\[\[([A-Za-z_][A-Za-z0-9_]*)\]\]/g, (_, n) => value(n))
    .replace(/\$([A-Za-z_][A-Za-z0-9_]*)/g, (_, n) => value(n));
  return { expr: out, unknown: [...unknown].sort() };
}

const SAMPLE = /^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{(?:[^"}]|"(?:[^"\\]|\\.)*")*\})?\s+(\S+)(?:\s+\S+)?\s*$/;

/** A Prometheus text exposition: its families (# TYPE) and samples. */
export function parseExposition(text) {
  const families = new Map();
  const samples = [];
  const problems = [];
  for (const [n, raw] of text.split('\n').entries()) {
    const line = raw.trim();
    if (!line) continue;
    const type = /^#\s*TYPE\s+(\S+)\s+(\S+)/.exec(line);
    if (type) {
      families.set(type[1], type[2]);
      continue;
    }
    if (line.startsWith('#')) continue;
    const m = SAMPLE.exec(line);
    if (!m) {
      problems.push(`line ${n + 1}: not a sample: ${line}`);
      continue;
    }
    const [, name, labels = '', value] = m;
    const family = familyOf(name, families);
    if (!family) problems.push(`line ${n + 1}: ${name} belongs to no # TYPE family`);
    samples.push({ name, labels, value: Number(value), family, type: family ? families.get(family) : undefined });
  }
  return { families, samples, problems };
}

function familyOf(name, families) {
  if (families.has(name)) return name;
  for (const s of ['_bucket', '_sum', '_count']) {
    const base = name.slice(0, -s.length);
    if (name.endsWith(s) && families.get(base) === 'histogram') return base;
  }
  return undefined;
}

/** The label names of a sample's `{...}`, le left out. */
function labelNames(labels) {
  return [...labels.matchAll(/([a-zA-Z_][a-zA-Z0-9_]*)\s*=\s*"/g)].map((m) => m[1]).filter((n) => n !== 'le').sort();
}

/** The fixtures of a directory: every sample, and the problems against what each service exports. */
export function loadFixtures(dir, families = exportedFamilies()) {
  const problems = [];
  const samples = [];
  const files = fs.existsSync(dir) ? fs.readdirSync(dir).filter((n) => n.endsWith('.prom')).sort() : [];
  if (files.length === 0) problems.push(`${dir} holds no .prom fixture`);
  for (const f of files) {
    const service = FIXTURE_SERVICE[f];
    if (!service) {
      problems.push(`${f}: no service is named for this fixture (FIXTURE_SERVICE in scripts/ci/dashboard-queries.mjs)`);
      continue;
    }
    const parsed = parseExposition(fs.readFileSync(path.join(dir, f), 'utf8'));
    problems.push(...parsed.problems.map((p) => `${f}: ${p}`));
    for (const [family, type] of parsed.families) {
      const exported = families.get(family)?.get(service);
      if (!exported) {
        problems.push(`${f}: ${family} is not a family ${service} exports`);
        continue;
      }
      if (exported.type && exported.type !== type) problems.push(`${f}: ${family} is a ${type} here and a ${exported.type} in ${service}'s list`);
    }
    for (const s of parsed.samples) {
      const exported = s.family ? families.get(s.family)?.get(service) : undefined;
      if (exported?.labels) {
        const got = labelNames(s.labels);
        if (got.join(',') !== exported.labels.join(',')) problems.push(`${f}: ${s.name}${s.labels} has the labels [${got}], ${service} serves [${exported.labels}]`);
      }
    }
    samples.push(...parsed.samples);
  }
  return { samples, problems };
}

/** The queries of a dashboard: every Prometheus target and query variable. */
export function queriesOf(dash, file) {
  const out = [];
  const problems = [];
  for (const p of panelsOf(dash)) {
    for (const t of p.targets ?? []) {
      const type = (t.datasource ?? p.datasource ?? {}).type;
      if (type && type !== 'prometheus') continue;
      if (typeof t.expr !== 'string' || t.expr.trim() === '') {
        problems.push(`${file}: panel ${JSON.stringify(p.title)} target ${t.refId ?? '?'} has no expr`);
        continue;
      }
      out.push({ name: `${file}: panel ${JSON.stringify(p.title)} target ${t.refId ?? '?'}`, expr: t.expr });
    }
  }
  for (const v of dash.templating?.list ?? []) {
    if (v.type !== 'query') continue;
    const query = typeof v.query === 'string' ? v.query : v.query?.query;
    const name = `${file}: variable ${v.name}`;
    const lv = /^\s*label_values\(\s*(.+)\s*,\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*\)\s*$/s.exec(query ?? '');
    const qr = /^\s*query_result\(\s*(.+)\s*\)\s*$/s.exec(query ?? '');
    if (lv) out.push({ name, expr: withMatcher(lv[1], `${lv[2]}!=""`) });
    else if (qr) out.push({ name, expr: qr[1] });
    else problems.push(`${name}: the query ${JSON.stringify(query)} is not label_values(<selector>, <label>) or query_result(<expr>), so it cannot be tested`);
  }
  return { queries: out, problems };
}

/** A selector with one more matcher: label_values(sel, l) needs sel{l!=""}. */
export function withMatcher(selector, matcher) {
  const s = selector.trim();
  if (!s.endsWith('}')) return `${s}{${matcher}}`;
  const inner = s.slice(0, -1).replace(/,\s*$/, '');
  return inner.trimEnd().endsWith('{') ? `${inner}${matcher}}` : `${inner},${matcher}}`;
}

/** The input series promtool builds from the samples. */
export function inputSeries(samples) {
  return samples
    .filter((s) => Number.isFinite(s.value))
    .map((s) => {
      const counter = s.type === 'counter' || s.type === 'histogram';
      return { series: `${s.name}${s.labels}`, values: counter ? `0+${s.value}x90` : `${s.value}x90` };
    });
}

/** The promtool test file (JSON is YAML) that proves one query returns a result. */
export function promtoolTest(series, expr) {
  return {
    rule_files: ['rules.json'],
    evaluation_interval: '1m',
    tests: [
      {
        interval: '1m',
        input_series: series,
        promql_expr_test: [{ expr: `(count(${expr}) > bool 0) or vector(0)`, eval_time: '60m', exp_samples: [{ labels: '{}', value: 1 }] }],
      },
    ],
  };
}

const RULES = { groups: [{ name: 'dashboard-queries', rules: [{ record: 'dashboard_queries_loaded', expr: 'vector(1)' }] }] };

/** Runs promtool on one query; returns null when it returned a result, else promtool's output. */
export function evaluate(promtool, series, expr, tmpRoot) {
  const dir = fs.mkdtempSync(path.join(tmpRoot, 'q-'));
  fs.writeFileSync(path.join(dir, 'rules.json'), JSON.stringify(RULES));
  fs.writeFileSync(path.join(dir, 'test.json'), JSON.stringify(promtoolTest(series, expr)));
  const r = spawnSync(promtool, ['test', 'rules', 'test.json'], { cwd: dir, encoding: 'utf8' });
  if (r.error) return `promtool did not run: ${r.error.message}`;
  return r.status === 0 ? null : `${r.stdout}${r.stderr}`.trim();
}

/** Whether a promtool binary answers. */
export function havePromtool(promtool) {
  const r = spawnSync(promtool, ['--version'], { encoding: 'utf8' });
  return !r.error && r.status === 0;
}

/**
 * The whole check over a dashboards directory and a fixtures directory.
 * Returns {problems, checked, evaluated}; evaluated is false when promtool
 * was not available (and not required).
 */
export function check({ dashboards = DASHBOARDS, fixtures = FIXTURES, promtool = process.env.PROMTOOL || 'promtool', requirePromtool = process.env.DASHBOARD_QUERIES_REQUIRE_PROMTOOL === '1', families } = {}) {
  const problems = [];
  const fx = loadFixtures(fixtures, families ?? exportedFamilies());
  problems.push(...fx.problems);
  const known = new Set(fx.samples.map((s) => s.name));
  const files = fs.existsSync(dashboards) ? fs.readdirSync(dashboards).filter((n) => n.endsWith('.json') && !SKIPPED.has(n)).sort() : [];
  if (files.length === 0) problems.push(`${dashboards} holds no dashboard to test`);
  const queries = [];
  for (const f of files) {
    let dash;
    try {
      dash = JSON.parse(fs.readFileSync(path.join(dashboards, f), 'utf8'));
    } catch (err) {
      problems.push(`${f}: not valid JSON: ${err.message}`);
      continue;
    }
    const q = queriesOf(dash, f);
    problems.push(...q.problems);
    if (q.queries.length === 0) problems.push(`${f}: no Prometheus query to test`);
    for (const { name, expr } of q.queries) {
      const sub = substitute(expr);
      for (const u of sub.unknown) problems.push(`${name}: the Grafana variable $${u} has no test value (VARIABLES in scripts/ci/dashboard-queries.mjs)`);
      const unknown = [...metricNames(sub.expr)].filter((m) => !known.has(m)).sort();
      for (const m of unknown) problems.push(`${name}: reads ${m}, which no fixture under ${path.relative(ROOT, fixtures) || fixtures} records`);
      if (sub.unknown.length === 0 && unknown.length === 0) queries.push({ name, expr: sub.expr });
    }
  }
  let evaluated = false;
  if (havePromtool(promtool)) {
    evaluated = true;
    const series = inputSeries(fx.samples);
    const tmpRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'dashboard-queries-'));
    try {
      for (const { name, expr } of queries) {
        const out = evaluate(promtool, series, expr, tmpRoot);
        if (out !== null) problems.push(`${name}: returns nothing on the fixtures (or does not parse): ${expr}\n${out}`);
      }
    } finally {
      fs.rmSync(tmpRoot, { recursive: true, force: true });
    }
  } else if (requirePromtool) {
    problems.push(`DASHBOARD_QUERIES_REQUIRE_PROMTOOL=1 and ${promtool} is not available`);
  }
  return { problems, checked: queries.length, evaluated, files };
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const [dashboards, fixtures] = process.argv.slice(2);
  const { problems, checked, evaluated, files } = check({ dashboards: dashboards ?? DASHBOARDS, fixtures: fixtures ?? FIXTURES });
  for (const p of problems) console.log(`::error::${p}`);
  if (problems.length) process.exit(1);
  console.log(`dashboard queries: ${checked} quer${checked === 1 ? 'y' : 'ies'} of ${files.join(', ')} read only recorded series${evaluated ? ' and return a result' : '; promtool not available, results not evaluated'}`);
}
