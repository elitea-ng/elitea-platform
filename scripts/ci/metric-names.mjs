#!/usr/bin/env node
// The metric names the services export, and the metric names a PromQL
// expression reads (ADR-0058 E8.16a #2454, E8.17 #2455).
//
// A dashboard panel or an alert rule over a series nothing exports never
// shows anything and never fires, and nothing says so. This module is the
// one place that knows what each service exports:
//
//   main     services/elitea-main/cmd/elitea-main/testdata/metrics-names.txt
//            ("name type"; TestMetricsListenerNames holds it to the scrape)
//   worker   services/elitea-worker-rust/tests/testdata/metrics-families.txt
//            ("name type labels"; tests/metrics_scrape.rs holds it)
//   supervisor services/elitea-worker-rust/tests/testdata/
//            supervisor-metrics-families.txt ("name type labels";
//            tests/supervisor_metrics.rs holds it)
//   scheduler services/elitea-scheduler/cmd/elitea-scheduler/testdata/
//            metrics-names.txt ("name type"; TestHealthPortMetricNames holds it)
//   gateway  the gateway's Go sources (tests excluded): each family's
//            `Name: "gateway_...", Kind: "..."` (with its type) and each
//            hand-written metric constant, a line `[const] [mM]etric... =
//            "gateway_..."` or `"db_pool_..."` (the pool statistics,
//            pool_metrics.go). Other `gateway_...` strings (a log key, a
//            comparison) are not metric names and are not read.
//   external families of components outside this repository that the chart
//            scrapes or documents scraping: listed below with their source
//
// CLI: node scripts/ci/metric-names.mjs <exprs.json> [repo-root]
//   exprs.json is a JSON array of {"name": ..., "expr": ...} (an alert rule
//   or a panel target). Exits 1 naming each expression that reads a metric
//   no service exports.
import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

/** Families of components outside this repository, each with where it comes from. */
export const EXTERNAL = new Map([
  ['up', { type: 'gauge', source: 'Prometheus itself, one series per scrape target' }],
  ['nats_consumer_num_pending', { type: 'gauge', source: 'prometheus-nats-exporter -jsz=all -prefix=nats (the chart\'s NATS exporter sidecar)' }],
  ['nats_stream_total_messages', { type: 'gauge', source: 'prometheus-nats-exporter -jsz=all -prefix=nats' }],
  ['nats_stream_total_bytes', { type: 'gauge', source: 'prometheus-nats-exporter -jsz=all -prefix=nats' }],
  ['nats_stream_last_seq', { type: 'gauge', source: 'prometheus-nats-exporter -jsz=all -prefix=nats' }],
  ['nats_stream_limit_bytes', { type: 'gauge', source: 'prometheus-nats-exporter -jsz=all -prefix=nats (collector/jsz.go: the stream\'s configured max_bytes, -1 for none)' }],
  ['nats_varz_connections', { type: 'gauge', source: 'prometheus-nats-exporter -varz -prefix=nats (the server\'s /varz "connections")' }],
  ['nats_varz_max_connections', { type: 'gauge', source: 'prometheus-nats-exporter -varz -prefix=nats (the server\'s /varz "max_connections")' }],
  ['nats_varz_slow_consumers', { type: 'gauge', source: 'prometheus-nats-exporter -varz -prefix=nats (the server\'s /varz "slow_consumers")' }],
  ['certmanager_certificate_expiration_timestamp_seconds', { type: 'gauge', source: 'the cert-manager controller (not scraped by this chart)' }],
]);

/** "name type" lines (main) or "name type labels" lines (worker); # comments skipped. */
export function parseNameList(text) {
  const out = new Map();
  for (const raw of text.split('\n')) {
    const line = raw.trim();
    if (!line || line.startsWith('#')) continue;
    const [name, type, labels] = line.split(/\s+/);
    out.set(name, { type, labels: labels && labels !== '-' ? labels.split(',').sort() : labels === '-' ? [] : undefined });
  }
  return out;
}

/**
 * The gateway metric names of one Go source: the families it declares
 * (`Name: "gateway_...", Kind: "counter"`, typed) and its metric constants (a
 * line `[const] Metric... = "gateway_..."`, of unknown type).
 */
export function gatewaySourceNames(src) {
  const out = new Map();
  for (const m of src.matchAll(/\bName:\s*"(gateway_[a-z0-9_]+)",\s*Kind:\s*"([a-z]+)"/g)) out.set(m[1], { type: m[2] });
  for (const m of src.matchAll(/^\s*(?:const\s+)?[mM]etric[A-Za-z0-9_]*\s*=\s*"((?:gateway|db_pool)_[a-z0-9_]+)"/gm)) {
    if (!out.has(m[1])) out.set(m[1], { type: undefined });
  }
  return out;
}

/** The gateway's metric names, from its Go sources (tests excluded). */
export function gatewayNames(root) {
  const out = new Map();
  const walk = (dir) => {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.name.endsWith('.go') && !e.name.endsWith('_test.go')) {
        for (const [name, v] of gatewaySourceNames(fs.readFileSync(p, 'utf8'))) if (!out.has(name) || v.type) out.set(name, v);
      }
    }
  };
  walk(path.join(root, 'services/elitea-llm-gateway'));
  return out;
}

/**
 * Every exported family: name -> Map(service -> {type, labels}). One name may
 * be served by more than one service (db_pool_* by Main and the worker).
 */
export function exportedFamilies(root = REPO) {
  const out = new Map();
  const add = (service, names) => {
    for (const [name, v] of names) {
      if (!out.has(name)) out.set(name, new Map());
      out.get(name).set(service, v);
    }
  };
  add('main', parseNameList(fs.readFileSync(path.join(root, 'services/elitea-main/cmd/elitea-main/testdata/metrics-names.txt'), 'utf8')));
  add('worker', parseNameList(fs.readFileSync(path.join(root, 'services/elitea-worker-rust/tests/testdata/metrics-families.txt'), 'utf8')));
  add('supervisor', parseNameList(fs.readFileSync(path.join(root, 'services/elitea-worker-rust/tests/testdata/supervisor-metrics-families.txt'), 'utf8')));
  add('scheduler', parseNameList(fs.readFileSync(path.join(root, 'services/elitea-scheduler/cmd/elitea-scheduler/testdata/metrics-names.txt'), 'utf8')));
  add('gateway', gatewayNames(root));
  add('external', EXTERNAL);
  return out;
}

/**
 * The sample names a family list serves: a histogram serves _bucket, _sum and
 * _count; a family of unknown type (gateway constants) is allowed all of them.
 */
export function sampleNames(families) {
  const out = new Set();
  for (const [name, byService] of families) {
    for (const { type } of byService.values()) {
      if (type === undefined || type === 'histogram') for (const s of ['_bucket', '_sum', '_count']) out.add(name + s);
      if (type !== 'histogram') out.add(name);
    }
  }
  return out;
}

const KEYWORDS = new Set([
  'by', 'without', 'on', 'ignoring', 'group_left', 'group_right', 'offset', 'bool',
  'and', 'or', 'unless', 'atan2', 'inf', 'nan', 'start', 'end',
]);

/** The metric names a PromQL expression reads (functions, keywords, labels and durations left out). */
export function metricNames(expr) {
  const names = new Set();
  for (const m of expr.matchAll(/__name__\s*=\s*"([a-zA-Z_:][a-zA-Z0-9_:]*)"/g)) names.add(m[1]);
  let s = expr.replace(/#[^\n]*/g, ' ');
  s = s.replace(/"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|`[^`]*`/g, '""');
  s = s.replace(/\{[^}]*\}/g, ' ');
  s = s.replace(/\[[^\]]*\]/g, ' ');
  s = s.replace(/\b(?:by|without|on|ignoring|group_left|group_right)\s*\([^)]*\)/gi, ' ');
  for (const m of s.matchAll(/(?<![\w:.])([a-zA-Z_:][a-zA-Z0-9_:]*)(\s*\()?/g)) {
    if (m[2]) continue;
    if (KEYWORDS.has(m[1].toLowerCase())) continue;
    names.add(m[1]);
  }
  return names;
}

/** The problems of a list of {name, expr}: each metric no service exports. */
export function unknownMetrics(entries, families) {
  const known = sampleNames(families);
  const out = [];
  for (const { name, expr } of entries) {
    for (const metric of [...metricNames(expr)].sort()) {
      if (!known.has(metric)) out.push(`${name}: reads ${metric}, which no service exports (scripts/ci/metric-names.mjs)`);
    }
  }
  return out;
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const [file, root = REPO] = process.argv.slice(2);
  if (!file) {
    console.error('usage: node scripts/ci/metric-names.mjs <exprs.json> [repo-root]');
    process.exit(2);
  }
  const entries = JSON.parse(fs.readFileSync(file, 'utf8'));
  if (!Array.isArray(entries) || entries.length === 0) {
    console.log(`::error::${file} holds no expression: the check found nothing to check`);
    process.exit(1);
  }
  const problems = unknownMetrics(entries, exportedFamilies(root));
  for (const p of problems) console.log(`::error::${p}`);
  if (problems.length) process.exit(1);
  console.log(`metric names: ${entries.length} expression(s) read only exported metrics`);
}
