#!/usr/bin/env node
// The guardrail outcome vocabulary agrees everywhere it is listed (ADR-0058
// decision 1, issue 2487).
//
// libs/go/guardrailoutcome owns the actions, the outcomes, the security
// signal dispositions and the outcome -> disposition mapping. The places
// that cannot import it are compared with it here:
//
//   - sql:      the newest `action IN (...)` and `outcome IN (...)` CHECKs of
//               gateway.guardrail_verdicts in
//               services/elitea-main/migrations/shared/*.sql;
//   - openapi:  the `action` and `outcome` enums of RunGuardrailVerdict in
//               services/elitea-main/api/openapi/v2.yaml;
//   - schema:   the `disposition` enum of libs/jsonschema/audit/v1/event.schema.json;
//   - registry: `dispositions` of services/elitea-main/internal/securitysignal/registry.go,
//               whose constants must be the package's;
//   - mapping:  every outcome but pass maps to a disposition of the list,
//               and pass maps to none.
//
// The check fails, naming the value and the list, when any list lacks a
// value another one has. elitea-main also compares the live CHECKs
// (guardrail_vocabulary_postgres_integration_test.go) and refuses outcome
// literals outside the package (guardrail_outcome_guard_test.go).
//
//   node scripts/ci/check-guardrail-outcomes.mjs

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const PATHS = {
  migrations: 'services/elitea-main/migrations/shared',
  lib: 'libs/go/guardrailoutcome/guardrailoutcome.go',
  openapi: 'services/elitea-main/api/openapi/v2.yaml',
  schema: 'libs/jsonschema/audit/v1/event.schema.json',
  registry: 'services/elitea-main/internal/securitysignal/registry.go',
};

const stripSQLComments = (text) => text.replace(/--[^\n]*/g, '');
const stripGoComments = (text) => text.replace(/\/\/[^\n]*/g, '');

// tableBody answers the text between the parentheses of `CREATE TABLE ...
// gateway.guardrail_verdicts (...)`, with its offset, or null.
function tableBody(text) {
  const m = /CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?gateway\.guardrail_verdicts\s*\(/i.exec(text);
  if (m === null) return null;
  let depth = 1;
  const open = m.index + m[0].length;
  for (let i = open; i < text.length; i++) {
    if (text[i] === '(') depth++;
    else if (text[i] === ')' && --depth === 0) return { offset: open, body: text.slice(open, i) };
  }
  return null;
}

// sqlValues reads the values of the newest CHECK on <column> of
// gateway.guardrail_verdicts among the migration files ({name, text}), in
// file name order. Only two places count, so a CHECK of another table in the
// same file is never read: a column CHECK inside `CREATE TABLE
// gateway.guardrail_verdicts (...)`, and a constraint named
// guardrail_verdicts_<column>_check (the names 0247 uses).
export function sqlValues(files, column) {
  let found = null;
  const values = (list) => [...list.matchAll(/'([a-z_]+)'/g)].map((m) => m[1]);
  const named = new RegExp(`\\bguardrail_verdicts_${column}_check\\s+CHECK\\s*\\(\\s*${column}\\s+IN\\s*\\(([^)]*)\\)`, 'gi');
  const inline = new RegExp(`\\b${column}\\s+[A-Z]+(?:\\(\\d+\\))?[^,]*?CHECK\\s*\\(\\s*${column}\\s+IN\\s*\\(([^)]*)\\)`, 'gi');
  for (const { name, text } of [...files].sort((a, b) => a.name.localeCompare(b.name))) {
    const stripped = stripSQLComments(text);
    let last = null;
    const table = tableBody(stripped);
    if (table !== null) {
      for (const m of table.body.matchAll(inline)) last = { at: table.offset + m.index, list: m[1] };
    }
    for (const m of stripped.matchAll(named)) {
      if (last === null || m.index > last.at) last = { at: m.index, list: m[1] };
    }
    if (last !== null) found = values(last.list);
  }
  if (found === null) throw new Error(`no ${column} CHECK of gateway.guardrail_verdicts in ${PATHS.migrations}`);
  return found;
}

// goConstants maps each `Name = "value"` constant of the library.
export function goConstants(goText) {
  const out = new Map();
  for (const m of stripGoComments(goText).matchAll(/^\s*([A-Z][A-Za-z0-9]*)\s*=\s*"([a-z_]+)"\s*$/gm)) out.set(m[1], m[2]);
  return out;
}

function resolve(names, constants, where) {
  return names.map((name) => {
    const value = constants.get(name);
    if (value === undefined) throw new Error(`${where} names ${name}, which ${PATHS.lib} does not define`);
    return value;
  });
}

// goList reads the names returned by `func <fn>() []string { return []string{...} }`.
export function goList(goText, fn) {
  const m = new RegExp(`func\\s+${fn}\\s*\\(\\)\\s*\\[\\]string\\s*\\{\\s*return\\s+\\[\\]string\\s*\\{([^}]*)\\}`).exec(
    stripGoComments(goText),
  );
  if (m === null) throw new Error(`no ${fn}() list in ${PATHS.lib}`);
  return resolve(m[1].split(/[\s,]+/).filter(Boolean), goConstants(goText), `${fn}()`);
}

// goMapping reads the `case X: return DispositionY, true` arms of Disposition.
export function goMapping(goText) {
  const text = stripGoComments(goText);
  const start = text.search(/func\s+Disposition\s*\(outcome string\)/);
  if (start < 0) throw new Error(`no Disposition function in ${PATHS.lib}`);
  const body = text.slice(start, start + text.slice(start).search(/\n\}/));
  const constants = goConstants(goText);
  const out = new Map();
  for (const m of body.matchAll(/case\s+([A-Za-z0-9]+)\s*:\s*return\s+([A-Za-z0-9]+)\s*,\s*true/g)) {
    out.set(...resolve([m[1], m[2]], constants, 'Disposition'));
  }
  return out;
}

// openapiEnum reads `<field>: { type: string, enum: [...] }` of the
// RunGuardrailVerdict schema.
export function openapiEnum(yamlText, field) {
  const start = yamlText.search(/^\s{4}RunGuardrailVerdict:\s*$/m);
  if (start < 0) throw new Error(`no RunGuardrailVerdict schema in ${PATHS.openapi}`);
  const rest = yamlText.slice(start);
  const next = rest.slice(1).search(/^\s{4}[A-Za-z0-9_]+:\s*$/m);
  const block = next < 0 ? rest : rest.slice(0, next + 1);
  const m = new RegExp(`^\\s+${field}:\\s*\\{[^}]*enum:\\s*\\[([^\\]]*)\\]`, 'm').exec(block);
  if (m === null) throw new Error(`no ${field} enum in RunGuardrailVerdict of ${PATHS.openapi}`);
  return m[1].split(',').map((v) => v.trim()).filter(Boolean);
}

// schemaDispositions reads the disposition enum of the audit event schema.
export function schemaDispositions(schemaText) {
  let found = null;
  const walk = (node) => {
    if (node === null || typeof node !== 'object') return;
    if (node.disposition && Array.isArray(node.disposition.enum)) found = node.disposition.enum;
    for (const v of Object.values(node)) walk(v);
  };
  walk(JSON.parse(schemaText));
  if (found === null) throw new Error(`no disposition enum in ${PATHS.schema}`);
  return found;
}

// registryDispositions reads `var dispositions = []Disposition{...}` and
// resolves each name through the registry's `DispositionX Disposition =
// guardrailoutcome.DispositionX` constants.
export function registryDispositions(registryText, libText) {
  const text = stripGoComments(registryText);
  const m = /var\s+dispositions\s*=\s*\[\]Disposition\s*\{([^}]*)\}/.exec(text);
  if (m === null) throw new Error(`no dispositions list in ${PATHS.registry}`);
  const libConstants = goConstants(libText);
  const own = new Map();
  for (const c of text.matchAll(/^\s*(Disposition[A-Za-z]+)\s+Disposition\s*=\s*(\S+)\s*$/gm)) own.set(c[1], c[2]);
  return m[1]
    .split(/[\s,]+/)
    .filter(Boolean)
    .map((name) => {
      const ref = own.get(name);
      if (ref === undefined) throw new Error(`registry.go lists ${name}, which it does not define`);
      const lib = /^guardrailoutcome\.([A-Za-z]+)$/.exec(ref);
      if (lib === null) throw new Error(`registry.go defines ${name} as ${ref}, not as a guardrailoutcome constant`);
      return resolve([lib[1]], libConstants, `registry.go ${name}`)[0];
    });
}

// compare answers one line per value a list lacks.
export function compare(kind, lists) {
  const all = new Set(Object.values(lists).flat());
  const out = [];
  for (const value of [...all].sort()) {
    const missing = Object.entries(lists).filter(([, values]) => !values.includes(value)).map(([list]) => list);
    if (missing.length > 0) {
      const has = Object.keys(lists).filter((list) => !missing.includes(list));
      out.push(`${kind} ${value} is in ${has.join(', ')} but missing from ${missing.join(', ')}`);
    }
  }
  return out;
}

// checkMapping answers the outcomes with no disposition (pass excepted),
// pass with one, and dispositions outside the list.
export function checkMapping(outcomes, dispositions, mapping) {
  const out = [];
  for (const o of outcomes) {
    if (o === 'pass') {
      if (mapping.has(o)) out.push('outcome pass maps to a disposition: a pass is never a signal');
    } else if (!mapping.has(o)) {
      out.push(`outcome ${o} has no disposition in Disposition()`);
    }
  }
  for (const [o, d] of mapping) {
    if (!outcomes.includes(o)) out.push(`Disposition() maps ${o}, which is not an outcome`);
    if (!dispositions.includes(d)) out.push(`outcome ${o} maps to ${d}, which is not a disposition`);
  }
  return out;
}

export function read(repo) {
  const dir = path.join(repo, PATHS.migrations);
  const migrations = fs
    .readdirSync(dir)
    .filter((name) => name.endsWith('.sql'))
    .map((name) => ({ name, text: fs.readFileSync(path.join(dir, name), 'utf8') }));
  const lib = fs.readFileSync(path.join(repo, PATHS.lib), 'utf8');
  const yaml = fs.readFileSync(path.join(repo, PATHS.openapi), 'utf8');
  return {
    actions: { go: goList(lib, 'Actions'), sql: sqlValues(migrations, 'action'), openapi: openapiEnum(yaml, 'action') },
    outcomes: { go: goList(lib, 'Outcomes'), sql: sqlValues(migrations, 'outcome'), openapi: openapiEnum(yaml, 'outcome') },
    dispositions: {
      go: goList(lib, 'Dispositions'),
      schema: schemaDispositions(fs.readFileSync(path.join(repo, PATHS.schema), 'utf8')),
      registry: registryDispositions(fs.readFileSync(path.join(repo, PATHS.registry), 'utf8'), lib),
    },
    mapping: goMapping(lib),
  };
}

export function check(repo) {
  const r = read(repo);
  return [
    ...compare('action', r.actions),
    ...compare('outcome', r.outcomes),
    ...compare('disposition', r.dispositions),
    ...checkMapping(r.outcomes.go, r.dispositions.go, r.mapping),
  ];
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const problems = check(repo);
  for (const p of problems) console.error(`::error::${p}`);
  if (problems.length > 0) {
    console.error('Keep every list equal to libs/go/guardrailoutcome (issue 2487; see scripts/ci/check-guardrail-outcomes.mjs).');
    process.exit(1);
  }
  const r = read(repo);
  console.log(`guardrail vocabulary agrees: outcomes ${r.outcomes.go.join(', ')}; actions ${r.actions.go.join(', ')}`);
}
