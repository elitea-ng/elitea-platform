#!/usr/bin/env node
// The multi-tenant vendor domains are one list, kept twice (ADR-0058 E4.2,
// issue 2389).
//
// A wildcard allowlist entry on a multi-tenant vendor domain
// (main.auditExport.allowedTargets[], "*.splunkcloud.com") admits every
// tenant of that vendor. The chart refuses it at render
// (deploy/helm/elitea/templates/main/_audit-export-targets.tpl,
// `$vendorSuffixes := list ...`) and elitea-main refuses it at start
// (services/elitea-main/internal/auditexport/targetpolicy.go,
// `multiTenantVendorSuffixes = []string{...}`). Two copies drift; this check
// fails when they differ, and fails, rather than passes, when either list
// cannot be read or is empty.
//
//   node scripts/ci/check-audit-export-suffixes.mjs

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const PATHS = {
  go: 'services/elitea-main/internal/auditexport/targetpolicy.go',
  template: 'deploy/helm/elitea/templates/main/_audit-export-targets.tpl',
};

const stripGoComments = (text) => text.replace(/\/\/[^\n]*/g, '');

const quoted = (text) => [...text.matchAll(/"([^"\\]*)"/g)].map((m) => m[1]);

// goSuffixes reads the multiTenantVendorSuffixes block; null when absent.
export function goSuffixes(text) {
  const m = /\bmultiTenantVendorSuffixes\s*=\s*\[\]string\s*\{([^}]*)\}/.exec(stripGoComments(text));
  return m ? quoted(m[1]) : null;
}

// templateSuffixes reads the `$vendorSuffixes := list ...` line; null when
// absent or given more than once.
export function templateSuffixes(text) {
  const lines = text.split('\n').filter((line) => /\$vendorSuffixes\s*:=\s*list\b/.test(line));
  if (lines.length !== 1) return null;
  const m = /\$vendorSuffixes\s*:=\s*list((?:\s+"[^"]*")*)/.exec(lines[0]);
  return m ? quoted(m[1]) : null;
}

// check answers the problems; [] when the two lists are equal and not empty.
export function check(goText, templateText) {
  const problems = [];
  const go = goSuffixes(goText);
  const tpl = templateSuffixes(templateText);
  if (!go || go.length === 0) problems.push(`no multiTenantVendorSuffixes = []string{...} list (or an empty one) in ${PATHS.go}`);
  if (!tpl || tpl.length === 0) problems.push(`no single $vendorSuffixes := list ... line (or an empty one) in ${PATHS.template}`);
  if (problems.length > 0) return problems;
  for (const [name, list] of [[PATHS.go, go], [PATHS.template, tpl]]) {
    const dup = list.filter((s, i) => list.indexOf(s) !== i);
    if (dup.length > 0) problems.push(`${name} lists ${dup.join(', ')} more than once`);
  }
  const onlyGo = go.filter((s) => !tpl.includes(s));
  const onlyTpl = tpl.filter((s) => !go.includes(s));
  if (onlyGo.length > 0) problems.push(`${onlyGo.join(', ')} refused by ${PATHS.go} but not by ${PATHS.template}`);
  if (onlyTpl.length > 0) problems.push(`${onlyTpl.join(', ')} refused by ${PATHS.template} but not by ${PATHS.go}`);
  return problems;
}

function main() {
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const read = (p) => {
    try {
      return fs.readFileSync(path.join(root, p), 'utf8');
    } catch {
      return '';
    }
  };
  const problems = check(read(PATHS.go), read(PATHS.template));
  for (const p of problems) console.error(`check-audit-export-suffixes: ${p}`);
  if (problems.length > 0) process.exit(1);
  console.log('check-audit-export-suffixes: the chart and elitea-main refuse the same vendor domains');
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main();
