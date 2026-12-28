#!/usr/bin/env node
// Applies the rename of epic 4671 to a tree: the text passes of
// docs/console-rename-inventory.md, "apply.mjs". It decides the text; nobody
// resolves a conflict by hand. Run it again on a moving main: every pass is
// idempotent (a second run changes nothing).
//
//   node scripts/console-rename/apply.mjs [--root <dir>] [--dry-run]
//        [--routes <walk file>] [--released-ref <git tag>] [--help]
//   An option that is not listed is an error (exit 2), never a real run.
//
// Passes (the numbers of the inventory):
//   1. API paths: every old path of the table of api-paths.mjs, longest first,
//      in text files, where it starts at a path boundary (after a quote, a
//      space, `(`, `:` or `/api/v2`) and does not continue as a word.
//   2. The console address /admin/app -> /console.
//   3. The MCP address /mcp/admin -> /mcp/console.
//   4. Docs: the section directory moves, and the targets of links into it
//      are rewritten.
// Words (5) go through a reviewed table of keys, not through this script.
// Regeneration (6) is a list of commands, printed at the end; they need Go
// and node_modules and are run by the person who runs this script.
//
// Never touched: released upgrade notes (the files of --released-ref, read with
// git ls-tree; without it every file of docs/upgrading), the old v1 lock,
// migrations, legacy/, frontends/, elitea-sdk/, node_modules, binary files.

import { execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

import { SPEC, SURFACE, plan } from './api-paths.mjs';

export const DOCS_FROM = 'apps/elitea-docs/src/content/docs/admin';
export const DOCS_TO = 'apps/elitea-docs/src/content/docs/console';
export const DOCS_URL_FROM = '/admin/';
export const DOCS_URL_TO = '/console/';

const TEXT = /\.(go|ts|tsx|mjs|js|json|yaml|yml|md|mdx|txt|golden|toml|html|css|sql|rs|proto|sh|tmpl|snap)$/;
const NEVER = [
  /(^|\/)node_modules\//,
  /^legacy\//,
  /^frontends\//,
  /^elitea-sdk\//,
  /migrations\/old_console_mcp_address_postgres_integration_test\.go$/, // names the old address on purpose
  /(^|\/)migrations\/.*\.sql$/, // applied migrations are never edited; the Go tests beside them are
  /client-contract\/v[12]\.lock\.json$/, // a lock is made by its own update, never by a rewrite
  /scripts\/guid-switch\/contract-2[^/]*\.rules\.json$/, // pointers of the id conversion: changed by hand with it
  /^docs\/console-rename/, // the inventory and the table name the old paths on purpose
  /^scripts\/console-rename\//,
  /^scripts\/ci\/console-rename/,
  /^scripts\/ci\/upgrade-from-guid/, // the legs that start from a released version talk to its old addresses on purpose
  /^docs\/UPGRADING\.md$/, // the index of released notes is history
  /\.(png|webp|jpg|jpeg|gif|ico|woff2?|zip|gz)$/,
];

// What starts a path in text. `/api/v2` counts as a start, so `/api/v2/admin/x`
// matches the old path `/admin/x`.
const START = '(?<=[\'"`(\\s:=,\\[}]|^|/api/v2|https?://[^\\s\'"`/]+)';
const END = '(?![A-Za-z0-9_-])';

const escape = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

// A segment of a concrete path: no slash, no quote, no bracket, no query or fragment.
const VALUE = '[^/\\s"\'`()<>,;?#{}]+';
const hasParam = (path) => /\{[A-Za-z_]+\}/.test(path);

// Tests, docs and clients write a route with its parameters filled in (`/api/v2/admin/roles/administration/12`),
// not only as a pattern. For a path with parameters, a rule matches the same shape with any value in the
// place of a parameter, renames the literal segments as the table does, and turns the value
// `administration` into `console` where the parameter is `{mode}` or `{scope}`. A pattern as written
// (`/admin/roles/{mode}/{projectID}`) matches too: its braces count as a value.
function shapeRule(old, next) {
  const from = old.split('/');
  const to = next.split('/');
  if (from.length !== to.length) return null;
  const source = from
    .map((seg) => {
      if (/^\{[A-Za-z_]+\}$/.test(seg)) return `(?:${VALUE}|\\{[A-Za-z_]+\\})`;
      return escape(seg).replace(/\\\{[A-Za-z_]+\\\}/g, VALUE);
    })
    .join('/');
  const modeAt = new Set(from.flatMap((seg, i) => (seg === '{mode}' || seg === '{scope}' ? [i] : [])));
  const re = new RegExp(START + source + END, 'gm');
  const replacer = (match) => {
    const got = match.split('/');
    return got.map((seg, i) => (seg === 'administration' && modeAt.has(i) ? 'console' : from[i] === got[i] ? to[i] : seg)).join('/');
  };
  return [re, replacer];
}

// rules: [RegExp, replacement], longest old path first. A path without parameters is matched as written;
// a path with parameters is matched with its parameters filled in as well (shapeRule).
export function buildRules(rows) {
  // A route that only takes the mode value (`/elitea_core/audit/{mode}`) keeps its text, but its filled-in
  // forms (`/elitea_core/audit/administration`) change.
  const takesMode = (r) => r.old === r.next && /\{(mode|scope)\}/.test(r.old);
  const pairs = rows.filter((r) => (r.old !== r.next || takesMode(r)) && !r.old.endsWith('/')).map((r) => [r.old, r.next]);
  for (const [a, b] of [
    ['/mcp/admin', '/mcp/console'],
    ['/admin/app', '/console'],
  ]) pairs.push([a, b]);
  pairs.sort((x, y) => y[0].length - x[0].length);
  const rules = [];
  for (const [from, to] of pairs) {
    const shaped = hasParam(from) ? shapeRule(from, to) : null;
    rules.push(shaped ?? [new RegExp(START + escape(from) + END, 'gm'), to]);
  }
  return rules;
}

// A test mounts a handler under the console group by its first segment: `"/admin" + Path`, `r.Route("/admin"`.
// The group is not a whole path, so the table does not name it.
const GO_MOUNTS = [
  [/(["`])\/admin\1(?=\s*\+)/g, '$1/console$1'],
  [/\b(Route|Mount)\(\s*"\/admin"/g, '$1("/console"'],
];

// The docs section moved (pass 4), so a path that names its folder or its address as a path follows.
export function applyDocPaths(text) {
  return text.replace(/(content\/docs|\/docs)\/admin\//g, '$1/console/');
}

// The prefix of the console API as a whole, wherever a test or a text names it without a route of the table
// (`/api/v2/admin`, `/api/v2/admin/gated`). Not the folder `internal/api/v2/admin`, not `/api/v2/adminaccess`.
export function applyPrefix(text) {
  return text.replace(/(?<![A-Za-z0-9_.])\/api\/v2\/admin(?![A-Za-z0-9_-])/g, '/api/v2/console');
}

// A route pattern that names the mode as a literal segment (`/native_devices/administration/{deviceID}`), written
// without its group in front of it: the router registers it under the group, and a table of actions lists it
// behind a function. The segment after any other segment of a path is the mode; the docs folder
// `how-tos/administration` is a page, not a mode.
export function applyModeSegment(text) {
  return text.replace(/(?<=\/[A-Za-z0-9_{}-]+|\+\s*["`])\/administration(?![A-Za-z0-9_-])/g, (match, offset, whole) => {
    return /how-tos$/.test(whole.slice(Math.max(0, offset - 8), offset)) ? match : '/console';
  });
}

export function applyGoMounts(text) {
  let out = text;
  for (const [re, to] of GO_MOUNTS) out = out.replace(re, to);
  return out;
}

export function applyText(text, rules) {
  let out = text;
  for (const [re, to] of rules) out = out.replace(re, to);
  return out;
}

// Links into the moved docs section: markdown targets and `href`/`link` values.
export function rewriteDocLinks(text) {
  return text
    .replaceAll(`](${DOCS_URL_FROM}`, `](${DOCS_URL_TO}`)
    .replaceAll(`href="${DOCS_URL_FROM}`, `href="${DOCS_URL_TO}`)
    .replaceAll(`link: ${DOCS_URL_FROM}`, `link: ${DOCS_URL_TO}`);
}

export function trackedFiles(root) {
  return execFileSync('git', ['ls-files', '-z'], { cwd: root, maxBuffer: 1 << 28 })
    .toString()
    .split('\0')
    .filter(Boolean);
}

// The upgrade notes of a release are history. With a ref, the files of that
// ref; without one, every file now under docs/upgrading.
export function releasedNotes(root, files, ref) {
  if (!ref) return new Set(files.filter((f) => f.startsWith('docs/upgrading/')));
  const listed = execFileSync('git', ['ls-tree', '-r', '--name-only', ref, 'docs/upgrading'], { cwd: root })
    .toString()
    .split('\n')
    .filter(Boolean);
  return new Set(listed);
}

export const WHATS_NEW = 'apps/elitea-docs/src/content/whats-new';

// What's-new entries of a release say what was true then (decision D7): only the targets of their
// links into the moved section are rewritten, never the text. With a ref, the entries of that ref;
// without one, every entry now in the folder.
export function releasedWhatsNew(root, files, ref) {
  if (!ref) return new Set(files.filter((f) => f.startsWith(WHATS_NEW + '/')));
  const listed = execFileSync('git', ['ls-tree', '-r', '--name-only', ref, WHATS_NEW], { cwd: root })
    .toString()
    .split('\n')
    .filter(Boolean);
  return new Set(listed);
}

// The table is made from the spec and the surface file of a tree that still has the old names. On a tree that
// was rewritten already, `tableRef` names the commit to read them from, so that a new rule can be applied to
// the difference without rewriting history: only text that still holds an old name changes.
export function planFromRef(root, routes, tableRef) {
  if (!tableRef) return plan({ root, routes });
  const dir = mkdtempSync(join(tmpdir(), 'console-table-'));
  try {
    for (const file of [SPEC, SURFACE, routes].filter(Boolean)) {
      mkdirSync(dirname(join(dir, file)), { recursive: true });
      writeFileSync(join(dir, file), execFileSync('git', ['show', `${tableRef}:${file}`], { cwd: root, maxBuffer: 1 << 28 }));
    }
    return plan({ root: dir, routes });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

export function run({ root, dryRun = false, routes = '', releasedRef = '', tableRef = '', only = [], files = null, log = console.log }) {
  root = resolve(root);
  const { rows, failures } = planFromRef(root, routes, tableRef);
  if (failures.length) throw new Error('the table fails:\n' + failures.join('\n'));
  const rules = buildRules(rows);
  const all = (files ?? trackedFiles(root)).filter((f) => !only.length || only.some((prefix) => f.startsWith(prefix)));
  const released = releasedNotes(root, all, releasedRef);
  const linksOnly = releasedWhatsNew(root, all, releasedRef);
  const changed = [];
  for (const file of all) {
    if (!TEXT.test(file) || NEVER.some((re) => re.test(file)) || released.has(file)) continue;
    const path = join(root, file);
    if (!existsSync(path) || !statSync(path).isFile()) continue;
    const before = readFileSync(path, 'utf8');
    let after = linksOnly.has(file) ? before : applyText(before, rules);
    if (!linksOnly.has(file)) after = applyPrefix(applyDocPaths(after));
    if (!linksOnly.has(file) && file.endsWith('.go')) after = applyModeSegment(after);
    if (file.endsWith('.go') && !linksOnly.has(file)) after = applyGoMounts(after);
    if (file.startsWith('apps/elitea-docs/') || file.startsWith('docs/') || file.endsWith('.mdx')) after = rewriteDocLinks(after);
    if (after !== before) {
      changed.push(file);
      if (!dryRun) writeFileSync(path, after);
    }
  }
  // Pass 4: the section directory.
  const moved = [];
  for (const file of all) {
    if (!file.startsWith(DOCS_FROM + '/')) continue;
    const target = DOCS_TO + file.slice(DOCS_FROM.length);
    moved.push([file, target]);
    if (dryRun) continue;
    mkdirSync(dirname(join(root, target)), { recursive: true });
    renameSync(join(root, file), join(root, target));
  }
  log(`${changed.length} file(s) rewritten, ${moved.length} file(s) moved${dryRun ? ' (dry run)' : ''}`);
  return { changed, moved };
}

export const REGENERATE = [
  'git diff --name-only -- "*.go" | xargs gofmt -w   # a longer or shorter address moves the alignment of a table in a Go file',
  'node scripts/guid-switch/contract-2.mjs --check',
  'node scripts/guid-switch/server-types.mjs <tmp>/server-v2.yaml; (cd services/elitea-main && ~/go/bin/oapi-codegen --config api/openapi/oapi-codegen.yaml <tmp>/server-v2.yaml)',
  'UPDATE_GOLDEN=1 go test ./internal/agenticadmin/reads -run TestGeneratedSchemasAreCurrent; UPDATE_GOLDEN=1 go test ./internal/api/v2/adminmcp -run Golden',
  'UPDATE_GOLDEN=1 go test ./internal/api -run TestSealedSurfaceMatchesTheDrivenSurface',
  'go test ./internal/api/clientcontract -run TestClientContract -update   # v2 lock only',
  '(cd apps/elitea-web && node scripts/check-generated-client.mjs --write && node scripts/build-route-wiring-map.mjs && node scripts/check-spec-examples.mjs)',
];

export const USAGE = `usage: node scripts/console-rename/apply.mjs [--root <dir>] [--dry-run] [--routes <walk file>] [--released-ref <git tag>] [--table-ref <git ref>] [--only <prefixes>] [--help]

  --root <dir>           the tree to rewrite (default: the current directory)
  --dry-run              list what would change; change nothing
  --routes <file>        the router walk file (CONSOLE_ROUTES_OUT of TestWriteConsoleRoutesForTheRenameTable)
  --released-ref <tag>   the release whose upgrade notes are history and stay untouched (for example v9.0.1)
  --table-ref <ref>      read the spec and the surface file from this commit (for a tree that was rewritten already)
  --only <prefixes>      rewrite only the files under these path prefixes, separated by commas
  --help                 print this text and stop`;

const VALUE_OPTIONS = ['--root', '--routes', '--released-ref', '--table-ref', '--only'];
const FLAG_OPTIONS = ['--dry-run', '--help'];

// Reads the command line. An option that is not listed is an error: this script rewrites files, so a
// misspelt --dry-run must never turn into a real run. Returns {help, error, options}.
export function parseOptions(argv) {
  const options = { root: process.cwd(), dryRun: false, routes: '', releasedRef: '', tableRef: '', only: [] };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--help' || arg === '-h') return { help: true, options };
    if (arg === '--dry-run') {
      options.dryRun = true;
    } else if (VALUE_OPTIONS.includes(arg)) {
      const value = argv[i + 1];
      if (value === undefined || value.startsWith('--')) return { error: `${arg} needs a value`, options };
      options[{ '--root': 'root', '--routes': 'routes', '--released-ref': 'releasedRef', '--table-ref': 'tableRef', '--only': 'only' }[arg]] = arg === '--only' ? value.split(',').filter(Boolean) : value;
      i += 1;
    } else {
      return { error: `unknown option ${arg} (known: ${[...VALUE_OPTIONS, ...FLAG_OPTIONS].join(', ')})`, options };
    }
  }
  return { options };
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const { help, error, options } = parseOptions(process.argv.slice(2));
  if (help) {
    console.log(USAGE);
    process.exit(0);
  }
  if (error) {
    console.error(`${error}\n${USAGE}`);
    process.exit(2);
  }
  try {
    run({ root: options.root, dryRun: options.dryRun, routes: options.routes, releasedRef: options.releasedRef, tableRef: options.tableRef, only: options.only });
  } catch (e) {
    console.error(e.message);
    process.exit(1);
  }
  console.log('Now regenerate, from the batch rules item 5:\n  ' + REGENERATE.join('\n  '));
}
