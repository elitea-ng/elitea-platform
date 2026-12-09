#!/usr/bin/env node
// The JSON lint of every Grafana dashboard the chart ships (ADR-0058 E8.16a,
// #2454): each file under deploy/helm/elitea/files/dashboards/ is valid JSON
// with schemaVersion and a uid set, panel ids unique (rows and their nested
// panels included), at least one template variable of type datasource, and
// no hard-coded data source uid: every datasource uid (panels, targets,
// template variables, annotations) names one of the dashboard's datasource
// variables (`${name}` or `$name`), so a dashboard imported into another
// Grafana never points at a data source that exists only here.
//
// It fails, rather than passes, when the directory holds no dashboard.
//
//   node scripts/ci/dashboard-lint.mjs [dashboards-dir]
import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const DASHBOARDS = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../deploy/helm/elitea/files/dashboards');

/** Every panel of a dashboard, nested row panels included. */
export function panelsOf(dash) {
  const out = [];
  const walk = (panels) => {
    for (const p of panels ?? []) {
      out.push(p);
      walk(p.panels);
    }
  };
  walk(dash.panels);
  return out;
}

/** Every `datasource` object anywhere in the document, with where it sits. */
function datasourcesOf(value, where, out = []) {
  if (Array.isArray(value)) value.forEach((v, i) => datasourcesOf(v, `${where}[${i}]`, out));
  else if (value && typeof value === 'object') {
    for (const [k, v] of Object.entries(value)) {
      if (k === 'datasource' && v && typeof v === 'object' && !Array.isArray(v)) out.push({ where: `${where}.datasource`, ds: v });
      else if (k === 'datasource' && typeof v === 'string') out.push({ where: `${where}.datasource`, ds: { uid: v } });
      datasourcesOf(v, `${where}.${k}`, out);
    }
  }
  return out;
}

/** The problems of one dashboard file's text; [] when it is fine. */
export function lint(name, text) {
  let dash;
  try {
    dash = JSON.parse(text);
  } catch (err) {
    return [`${name}: not valid JSON: ${err.message}`];
  }
  if (!dash || typeof dash !== 'object' || Array.isArray(dash)) return [`${name}: the document is not a JSON object`];
  const problems = [];
  if (!Number.isInteger(dash.schemaVersion) || dash.schemaVersion <= 0) problems.push(`${name}: schemaVersion is not set`);
  if (typeof dash.uid !== 'string' || dash.uid === '') problems.push(`${name}: uid is not set`);
  if (typeof dash.title !== 'string' || dash.title === '') problems.push(`${name}: title is not set`);
  if (!Array.isArray(dash.panels) || dash.panels.length === 0) problems.push(`${name}: no panels`);
  const seen = new Map();
  for (const p of panelsOf(dash)) {
    if (!Number.isInteger(p.id)) {
      problems.push(`${name}: panel ${JSON.stringify(p.title ?? '')} has no integer id`);
      continue;
    }
    if (seen.has(p.id)) problems.push(`${name}: panel id ${p.id} is used by ${JSON.stringify(seen.get(p.id))} and ${JSON.stringify(p.title ?? '')}`);
    else seen.set(p.id, p.title ?? '');
  }
  const vars = (dash.templating?.list ?? []).filter((v) => v.type === 'datasource').map((v) => v.name);
  if (vars.length === 0) problems.push(`${name}: no template variable of type datasource`);
  const allowed = new Set(vars.flatMap((v) => [`\${${v}}`, `$${v}`]));
  for (const { where, ds } of datasourcesOf(dash, '$')) {
    if (ds.uid === undefined || ds.uid === null) continue;
    // Grafana's own annotation source is not a data source of this install.
    if (ds.type === 'grafana' || ds.type === 'datasource') continue;
    if (!allowed.has(ds.uid)) problems.push(`${name}: ${where} has the hard-coded uid ${JSON.stringify(ds.uid)}; use a datasource variable (${[...allowed].join(', ') || 'none defined'})`);
  }
  return problems;
}

/** The problems of every dashboard of a directory. */
export function lintDir(dir) {
  const files = fs.existsSync(dir) ? fs.readdirSync(dir).filter((n) => n.endsWith('.json')).sort() : [];
  const problems = [];
  if (files.length === 0) problems.push(`${dir} holds no dashboard: the lint found nothing to check`);
  for (const f of files) problems.push(...lint(f, fs.readFileSync(path.join(dir, f), 'utf8')));
  return { problems, files };
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const dir = process.argv[2] ?? DASHBOARDS;
  const { problems, files } = lintDir(dir);
  for (const p of problems) console.log(`::error::${p}`);
  if (problems.length) process.exit(1);
  console.log(`dashboard lint: ${files.length} dashboard(s) pass: ${files.join(', ')}`);
}
