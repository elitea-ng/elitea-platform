#!/usr/bin/env node
// Counts, per place, the files that still carry the old name or address, so
// that the numbers of docs/console-rename-inventory.md can be made again on a
// moving main (epic 4671, story 4780). Reads with `git grep`; changes nothing.
//
//   node scripts/console-rename/survey.mjs [--ref origin/main] [--list <label>]
//
// With --list the files of one row are printed instead of the counts.

import { execFileSync } from 'node:child_process';

const args = process.argv.slice(2);
const opt = (name, fallback) => {
  const i = args.indexOf(name);
  return i === -1 ? fallback : args[i + 1];
};
const ref = opt('--ref', 'HEAD');
const only = opt('--list', '');

// [label, extended regex, pathspecs]. The pathspecs are git pathspecs.
const ADDR = '/admin/app';
const API = '(/api/v2)?/admin/|"/admin"|`/admin';
const ROWS = [
  ['web: the route base /admin/app (source and scripts)', ADDR, ['apps/elitea-web', ':!apps/elitea-web/e2e', ':!apps/elitea-web/parity']],
  ['web: the route base /admin/app (e2e)', ADDR, ['apps/elitea-web/e2e']],
  ['web: the route base /admin/app (all of apps/elitea-web)', ADDR, ['apps/elitea-web']],
  ['server: /admin/app (services/elitea-main)', ADDR, ['services/elitea-main']],
  ['server: /api/v2/admin or /admin/ in Go outside tests and generated code', API, ['services/elitea-main/internal', 'services/elitea-main/cmd', ':!*_test.go', ':!*generated*', ':!*/testdata/*']],
  ['server: the MCP address /mcp/admin', '/mcp/admin', ['services', 'conformance', 'apps', 'deploy', 'scripts']],
  ['web: API paths /admin/ in source (not generated)', "['\"`]/(api/v2/)?admin/", ['apps/elitea-web/src', ':!*generated*']],
  ['web: generated client under src/shared/api/generated/admin', '.', ['apps/elitea-web/src/shared/api/generated/admin']],
  ['mobile: the one operation and its text', '/admin/security_signals|/mcp/admin', ['apps/elitea-mobile']],
  ['deploy: ADMIN_UI_STATIC_DIR and the console address', 'ADMIN_UI_|/admin/app|/api/v2/admin', ['deploy']],
  ['docs: pages under apps/elitea-docs/src/content/docs/admin', '.', ['apps/elitea-docs/src/content/docs/admin']],
  ['docs: pages elsewhere that name /admin/app or /api/v2/admin', '/admin/app|/api/v2/admin|/mcp/admin', ['apps/elitea-docs/src/content', ':!apps/elitea-docs/src/content/docs/admin', ':!apps/elitea-docs/src/content/whats-new']],
  ['docs: what is new entries that name the old address (stay)', '/admin/app|/api/v2/admin|/mcp/admin', ['apps/elitea-docs/src/content/whats-new']],
  ['docs: released upgrade notes that name the old address (stay)', '/admin/app|/api/v2/admin|/mcp/admin', ['docs/upgrading']],
  ['docs: other files under docs/', '/admin/app|/api/v2/admin|/mcp/admin', ['docs', ':!docs/upgrading', ':!docs/console-rename-*']],
  ['scripts and workflows', '/admin/app|/api/v2/admin|/mcp/admin|pages/admin|entries/admin|journeys/admin', ['scripts', '.github', ':!scripts/console-rename', ':!scripts/guid-switch']],
  ['conformance clients', '/mcp/admin|/api/v2/admin|/admin/', ['conformance']],
  ['i18n: values that name the product place (en)', 'Admin portal|Admin UI|Elitea Admin|Admin console', ['apps/elitea-web/src/shared/i18n/en.json']],
];

function files(regex, specs) {
  try {
    const out = execFileSync('git', ['grep', '-l', '-E', regex, ref, '--', ...specs], { encoding: 'utf8', maxBuffer: 1 << 26 });
    return out.split('\n').filter(Boolean).map((l) => l.replace(`${ref}:`, ''));
  } catch (e) {
    if (e.status === 1) return [];
    throw e;
  }
}

for (const [label, regex, specs] of ROWS) {
  const list = files(regex, specs);
  if (only) {
    if (label === only) console.log(list.join('\n'));
    continue;
  }
  console.log(`${String(list.length).padStart(5)}  ${label}`);
}
