#!/usr/bin/env node
// The table "old API path -> new API path" of the Console rename (epic 4671,
// story 4780). No dependencies; reads text only.
//
//   node scripts/console-rename/api-paths.mjs [--spec <v2.yaml>] [--surface <administration_surface.txt>]
//        [--root <repo root, for --verify-extras>] [--out <file>] [--check] [--verify-extras]
//
// Sources, so that the table can be made again on a moving main:
//   1. services/elitea-main/api/openapi/v2.yaml: every key under `paths:`.
//   2. services/elitea-main/internal/adminaccess/administration_surface.txt:
//      the routes the driven router registers on the administration surface.
//      A route that the spec does not hold is listed as "router" (outside the
//      spec). It covers the `{mode}` twins too.
//   2b. optional --routes <file>: more "METHOD /api/v2/..." lines, one per
//      route, from a walk of the real router (chi.Walk). The surface file lists
//      only the gated routes; a complete walk is the source that makes the
//      table complete. Merged with 2.
//   3. EXTRAS below: routes that neither file lists (the console build, the
//      MCP endpoint and its discovery document). With --verify-extras each
//      one must still be found in its source file, so a moved constant fails
//      here and the table cannot go stale unseen.
//
// The rule (the owner's decisions of 2026-12-24): a path segment that is
// exactly `admin` or exactly `administration` becomes `console`. A segment
// that only contains the word (`administration_roles`, `admin_scopes`) is
// kept, because it names a stored thing; see KEEP. OVERRIDES holds the few
// paths where the plain rule is not the recommendation.
//
// It fails (exit 1) when two old paths meet on one new path, or when a new
// path is already an existing path. With --check it prints no table.
// Everything that needs a decision is also written into the table, in the
// column "class".

import { readFileSync, writeFileSync, existsSync } from 'node:fs';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const args = process.argv.slice(2);
const opt = (name, fallback) => {
  const i = args.indexOf(name);
  return i === -1 ? fallback : args[i + 1];
};
const flag = (name) => args.includes(name);

export const SPEC = 'services/elitea-main/api/openapi/v2.yaml';
export const SURFACE = 'services/elitea-main/internal/adminaccess/administration_surface.txt';

// Segments that contain the word but are kept, with the reason.
export const KEEP = new Map([
  ['administration_roles', 'names the kind of role (an administration role, a stored mode)'],
  ['admin_scopes', 'names the token column admin_scopes and the body field of the same name'],
]);

// Paths where the plain rule is not the recommendation. Old path -> [new path, reason].
export const OVERRIDES = new Map([
  [
    '/admin/console',
    ['/console/capabilities', 'owner decision D2: the document of what the caller may do; avoids /console/console'],
  ],
  [
    '/admin/console/items/{item_id}',
    ['/console/capabilities/items/{item_id}', 'follows /admin/console (D2)'],
  ],
  [
    '/elitea_core/admin_published_agents/administration',
    ['/elitea_core/published_agents/console', 'the resource name loses its prefix; the shape is <resource>/<mode> like its neighbours'],
  ],
]);

// Routes in no file this script reads. `file` and `needle` prove they still exist.
export const EXTRAS = [
  {
    old: '/mcp/admin',
    next: '/mcp/console',
    cls: 'mcp',
    note: 'the administration tools over MCP; the audience of a token. Clients are set up and sign in again.',
    file: 'services/elitea-main/internal/nativeauth/resource.go',
    needle: 'AdminMCPPath = "/mcp/admin"',
  },
  {
    old: '/.well-known/oauth-protected-resource/mcp/admin',
    next: '/.well-known/oauth-protected-resource/mcp/console',
    cls: 'mcp',
    note: 'RFC 9728 discovery document of that endpoint: the prefix plus the endpoint path.',
    file: 'services/elitea-main/internal/api/v2/adminmcp/metadata.go',
    needle: 'ProtectedResourceMetadataPrefix + nativeauth.AdminMCPPath',
  },
  {
    old: '/admin/app/',
    next: '/console/',
    cls: 'ui',
    note: 'the console build and its deep links (not under /api/v2).',
    file: 'services/elitea-main/internal/consoleaddr/consoleaddr.go',
    needle: 'UIBase = "/admin/app"',
  },
];

const read = (file) => readFileSync(file, 'utf8');

// ---- 1. the spec -----------------------------------------------------------
const METHODS = new Set(['get', 'put', 'post', 'delete', 'patch', 'head', 'options']);

export function specPaths(text) {
  const out = new Map(); // path -> Set(method)
  let inPaths = false;
  let current = null;
  for (const line of text.split('\n')) {
    if (/^paths:\s*$/.test(line)) {
      inPaths = true;
      continue;
    }
    if (!inPaths) continue;
    if (/^[A-Za-z]/.test(line)) break; // the next top-level key
    const p = /^ {2}(\/\S*):\s*$/.exec(line);
    if (p) {
      current = p[1];
      if (!out.has(current)) out.set(current, new Set());
      continue;
    }
    const m = /^ {4}([a-z]+):\s*$/.exec(line);
    if (m && current && METHODS.has(m[1])) out.get(current).add(m[1].toUpperCase());
  }
  return out;
}

// ---- 2. the surface file ---------------------------------------------------
export function surfaceRoutes(text) {
  const out = new Map(); // path (without /api/v2) -> Set(method)
  for (const raw of text.split('\n')) {
    const line = raw.trim();
    if (!line || line.startsWith('#')) continue;
    const m = /^([A-Z]+) \/api\/v2(\/\S*)$/.exec(line);
    if (!m) continue;
    if (!out.has(m[2])) out.set(m[2], new Set());
    out.get(m[2]).add(m[1]);
  }
  return out;
}

// Names of path parameters differ between the spec ({project_id}) and the
// router ({projectID}); compare the shape only.
export const shape = (path) => path.replace(/\{[^}]*\}/g, '{}');

// ---- the rule --------------------------------------------------------------
export function rename(path) {
  if (OVERRIDES.has(path)) return OVERRIDES.get(path)[0];
  return path
    .split('/')
    .map((segment) => (segment === 'admin' || segment === 'administration' ? 'console' : segment))
    .join('/');
}

export function classify(path) {
  const segments = path.split('/');
  const hasAdmin = segments.includes('admin');
  const hasMode = segments.includes('administration');
  const odd = segments.filter((s) => s !== 'admin' && s !== 'administration' && /admin/.test(s));
  const notes = [];
  if (OVERRIDES.has(path)) notes.push('override: ' + OVERRIDES.get(path)[1]);
  for (const s of odd) {
    const base = s.replace(/[:{}].*$/, '');
    if (KEEP.has(base)) notes.push(`kept segment ${base}: ${KEEP.get(base)}`);
    else if (!OVERRIDES.has(path)) notes.push(`NOT HANDLED: segment ${s} contains the word`);
  }
  let cls;
  if (OVERRIDES.has(path)) cls = 'special';
  else if (hasAdmin && hasMode) cls = 'admin+mode';
  else if (hasAdmin) cls = 'admin';
  else if (hasMode) cls = 'mode';
  else cls = 'kept';
  return { cls, notes };
}

// Routes whose `{mode}` or `{scope}` parameter takes `administration` as a
// value: the path text stays, the accepted value changes.
export const paramValued = (path) => /\{(mode|scope)\}/.test(path);

// ---- main ------------------------------------------------------------------
// The rows of the table, and what is wrong with it. o: root, spec, surface
// (paths relative to root), routes (an optional walk file), verifyExtras.
export function plan(o) {
  const root = resolve(o.root);
  const specFile = resolve(root, o.spec ?? SPEC);
  const surfaceFile = resolve(root, o.surface ?? SURFACE);
  const routesFile = o.routes ?? '';
  const failures = [];
  const spec = specPaths(read(specFile));
  const surface = existsSync(surfaceFile) ? surfaceRoutes(read(surfaceFile)) : new Map();
  if (routesFile) {
    for (const [path, methods] of surfaceRoutes(read(resolve(root, routesFile)))) {
      if (!surface.has(path)) surface.set(path, new Set());
      for (const m of methods) surface.get(path).add(m);
    }
  }

  const rows = []; // {old,next,methods,source,cls,notes}
  const specShapes = new Set([...spec.keys()].map(shape));
  for (const [path, methods] of spec) {
    const { cls, notes } = classify(path);
    if (paramValued(path)) notes.push('accepted value of the parameter: administration -> console; the old value must be refused');
    if (cls === 'kept' && !notes.length) continue;
    rows.push({ old: path, next: rename(path), methods: [...methods], source: 'spec', cls, notes });
  }
  for (const [path, methods] of surface) {
    if (specShapes.has(shape(path))) continue; // already a spec path
    const { cls, notes } = classify(path);
    if (paramValued(path)) {
      // The value of the parameter changes, and so does an `admin` segment before it; a parameter itself never does.
      rows.push({ old: path, next: rename(path), methods: [...methods], source: 'router', cls: 'param-value', notes: ['accepted value: administration -> console; the old value must be refused'] });
      continue;
    }
    if (cls === 'kept' && !notes.length) continue;
    rows.push({ old: path, next: rename(path), methods: [...methods], source: 'router', cls, notes });
  }
  for (const e of EXTRAS) {
    if (o.verifyExtras) {
      const file = resolve(root, e.file);
      if (!existsSync(file) || !read(file).includes(e.needle)) failures.push(`extra ${e.old}: "${e.needle}" not found in ${e.file}`);
    }
    rows.push({ old: e.old, next: e.next, methods: [], source: 'extra', cls: e.cls, notes: [e.note] });
  }

  // Unhandled words.
  for (const r of rows) for (const n of r.notes) if (n.startsWith('NOT HANDLED')) failures.push(`${r.old}: ${n}`);

  // Two old paths on one new path.
  const renamed = rows.filter((r) => r.cls !== 'param-value');
  const byNew = new Map();
  for (const r of renamed) {
    const key = shape(r.next);
    if (!byNew.has(key)) byNew.set(key, []);
    byNew.get(key).push(r);
  }
  for (const [key, list] of byNew) {
    const distinct = new Set(list.map((r) => shape(r.old)));
    if (distinct.size > 1) failures.push(`two old paths meet on ${key}: ${list.map((r) => r.old).join(' , ')}`);
  }

  // A new path that exists already (a path that is not renamed, or an old path that stays).
  const stays = new Set([...spec.keys(), ...surface.keys()].map(shape));
  for (const r of renamed) if (r.source !== 'extra') stays.delete(shape(r.old));
  for (const r of renamed) {
    if (r.source === 'extra') continue;
    if (stays.has(shape(r.next))) failures.push(`${r.old} -> ${r.next}: the new path exists already`);
  }

  // Warning, not a failure: a literal `administration` that becomes `console`
  // beside a `{mode}` or `{scope}` route of the same shape. After the rename
  // that route would answer the OLD value `administration` unless it refuses it.
  const twins = [];
  const allPaths = [...new Set([...spec.keys(), ...surface.keys()])].filter(paramValued);
  for (const r of renamed) {
    if (r.source === 'extra') continue;
    const oldSeg = r.old.split('/');
    const nextSeg = r.next.split('/');
    oldSeg.forEach((seg, i) => {
      if (seg !== 'administration' || nextSeg[i] !== 'console') return;
      for (const other of allPaths) {
        const o = rename(other).split('/');
        if (o.length !== nextSeg.length || !/^\{(mode|scope)\}$/.test(o[i])) continue;
        const same = o.every((x, j) => j === i || x === nextSeg[j] || (/^\{.*\}$/.test(x) && /^\{.*\}$/.test(nextSeg[j])));
        if (same) twins.push([r.next, rename(other)]);
      }
    });
  }

  rows.sort((a, b) => a.old.localeCompare(b.old));
  return { rows, failures, twins, spec };
}

function main() {
  const root = resolve(opt('--root', process.cwd()));
  const outFile = opt('--out', '');
  const { rows, failures, twins, spec } = plan({
    root,
    spec: opt('--spec', SPEC),
    surface: opt('--surface', SURFACE),
    routes: opt('--routes', ''),
    verifyExtras: flag('--verify-extras'),
  });
  const md = [];
  md.push('<!-- Generated by scripts/console-rename/api-paths.mjs. Do not edit by hand. -->');
  md.push('');
  const count = (f) => rows.filter(f).length;
  md.push(`Paths in the spec: ${spec.size}. Rows: ${rows.length} (spec ${count((r) => r.source === 'spec')}, router outside the spec ${count((r) => r.source === 'router')}, extras ${count((r) => r.source === 'extra')}).`);
  md.push(`Spec paths with an \`admin\` segment: ${[...spec.keys()].filter((p) => p.split('/').includes('admin')).length}. Spec paths with the mode value \`administration\`: ${[...spec.keys()].filter((p) => p.split('/').includes('administration')).length}.`);
  md.push('');
  md.push('| Old path | New path | Methods | Source | Class | Note |');
  md.push('| --- | --- | --- | --- | --- | --- |');
  for (const r of rows) {
    md.push(`| \`${r.old}\` | ${r.old === r.next ? '(same text)' : '`' + r.next + '`'} | ${r.methods.join(' ')} | ${r.source} | ${r.cls} | ${r.notes.join('; ')} |`);
  }
  if (twins.length) {
    md.push('');
    md.push('Routes that were `administration` and are now `console`, beside a `{mode}` or `{scope}` route of the same shape. After the rename that route would answer the old value `administration` unless it refuses it (an alias by accident):');
    md.push('');
    for (const [a, b] of [...new Map(twins.map((t) => [t.join('|'), t])).values()]) md.push(`- \`${a}\` beside \`${b}\``);
  }
  if (!flag('--check')) {
    const text = md.join('\n') + '\n';
    if (outFile) writeFileSync(resolve(root, outFile), text);
    else process.stdout.write(text);
  }
  if (failures.length) {
    for (const f of failures) console.error('FAIL: ' + f);
    process.exit(1);
  }
  console.error(`api-paths: ${rows.length} rows, no collision.`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main();
