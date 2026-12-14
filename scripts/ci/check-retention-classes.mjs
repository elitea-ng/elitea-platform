#!/usr/bin/env node
// The retention data classes agree everywhere they are listed (ADR-0058
// decision 7, issue 2331).
//
// The list of data classes lives in four places that drift apart:
//
//   - sql:        the newest `data_class IN (...)` CHECK of
//                 elitea_runtime.retention_policy in
//                 services/elitea-main/migrations/shared/*.sql;
//   - go:         `Classes` in services/elitea-main/internal/domain/retention/retention.go;
//   - web:        the `case` labels of classLabel in
//                 apps/elitea-web/src/pages/admin/RetentionOverrideForm.tsx
//                 (the label switch the admin retention page renders);
//   - enforcedBy: the keys of `enforcedBy` in
//                 services/elitea-main/internal/api/v2/retention/handler.go.
//
// The check fails, naming the class and the list, when any list lacks a
// class another one has.
//
//   node scripts/ci/check-retention-classes.mjs

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const PATHS = {
  migrations: 'services/elitea-main/migrations/shared',
  go: 'services/elitea-main/internal/domain/retention/retention.go',
  web: 'apps/elitea-web/src/pages/admin/RetentionOverrideForm.tsx',
  handler: 'services/elitea-main/internal/api/v2/retention/handler.go',
};

const quoted = (text, quote) => [...text.matchAll(new RegExp(`${quote}([a-z0-9_]+)${quote}`, 'g'))].map((m) => m[1]);

// sqlClasses reads the classes of the newest CHECK among the migration
// files ({name, text}), in file name order (the number decides). Only the
// constraint form `CHECK (data_class IN (...))` counts (any case, the column
// optionally in parentheses): a trigger or a
// function that tests a row's class (`NEW.data_class IN (...)`) is not the
// list of classes.
export function sqlClasses(files) {
  let found = null;
  for (const { name, text } of [...files].sort((a, b) => a.name.localeCompare(b.name))) {
    const stripped = text.replace(/--[^\n]*/g, '');
    const matches = [...stripped.matchAll(/CHECK\s*\(\s*\(?\s*data_class\s*\)?\s+IN\s*\(([^)]*)\)/gi)];
    if (matches.length > 0) found = { name, classes: quoted(matches[matches.length - 1][1], "'") };
  }
  if (found === null) throw new Error(`no data_class CHECK in ${PATHS.migrations}`);
  return found.classes;
}

// goConstants maps each `ClassX DataClass = "x"` constant to its value.
export function goConstants(goText) {
  const out = new Map();
  for (const m of goText.matchAll(/\b(Class[A-Za-z0-9]+)\s+DataClass\s*=\s*"([a-z0-9_]+)"/g)) out.set(m[1], m[2]);
  return out;
}

function resolve(names, constants, where) {
  return names.map((name) => {
    const value = constants.get(name);
    if (value === undefined) throw new Error(`${where} names ${name}, which retention.go does not define`);
    return value;
  });
}

// goClasses reads `var Classes = []DataClass{...}`.
export function goClasses(goText) {
  const m = /var\s+Classes\s*=\s*\[\]DataClass\s*\{([^}]*)\}/.exec(goText);
  if (m === null) throw new Error(`no Classes list in ${PATHS.go}`);
  const names = m[1].replace(/\/\/[^\n]*/g, '').split(/[\s,]+/).filter(Boolean);
  return resolve(names, goConstants(goText), 'Classes');
}

// webClasses reads the `case` labels of classLabel's switch.
export function webClasses(webText) {
  const start = webText.search(/function\s+classLabel\s*\(/);
  if (start < 0) throw new Error(`no classLabel in ${PATHS.web}`);
  const body = webText.slice(start);
  const end = body.search(/\n\}/);
  const fn = end < 0 ? body : body.slice(0, end);
  return [...fn.matchAll(/case\s+'([a-z0-9_]+)'\s*:/g)].map((m) => m[1]);
}

// enforcedByClasses reads the keys of the enforcedBy map.
export function enforcedByClasses(handlerText, goText) {
  const m = /var\s+enforcedBy\s*=\s*map\[retention\.DataClass\]string\s*\{([\s\S]*?)\n\}/.exec(handlerText);
  if (m === null) throw new Error(`no enforcedBy map in ${PATHS.handler}`);
  const names = [...m[1].matchAll(/^\s*retention\.(Class[A-Za-z0-9]+)\s*:/gm)].map((k) => k[1]);
  return resolve(names, goConstants(goText), 'enforcedBy');
}

// compare answers one line per class a list lacks.
export function compare(lists) {
  const all = new Set(Object.values(lists).flat());
  const out = [];
  for (const cls of [...all].sort()) {
    const missing = Object.entries(lists).filter(([, classes]) => !classes.includes(cls)).map(([list]) => list);
    if (missing.length > 0) {
      const has = Object.keys(lists).filter((list) => !missing.includes(list));
      out.push(`data class ${cls} is in ${has.join(', ')} but missing from ${missing.join(', ')}`);
    }
  }
  return out;
}

export function read(repo) {
  const dir = path.join(repo, PATHS.migrations);
  const migrations = fs
    .readdirSync(dir)
    .filter((name) => name.endsWith('.sql'))
    .map((name) => ({ name, text: fs.readFileSync(path.join(dir, name), 'utf8') }));
  const goText = fs.readFileSync(path.join(repo, PATHS.go), 'utf8');
  return {
    sql: sqlClasses(migrations),
    go: goClasses(goText),
    web: webClasses(fs.readFileSync(path.join(repo, PATHS.web), 'utf8')),
    enforcedBy: enforcedByClasses(fs.readFileSync(path.join(repo, PATHS.handler), 'utf8'), goText),
  };
}

export function check(repo) {
  return compare(read(repo));
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const problems = check(repo);
  for (const p of problems) console.error(`::error::${p}`);
  if (problems.length > 0) {
    console.error('Add the class to every list (ADR-0058 decision 7; see scripts/ci/check-retention-classes.mjs).');
    process.exit(1);
  }
  console.log(`retention classes agree: ${read(repo).sql.join(', ')}`);
}
