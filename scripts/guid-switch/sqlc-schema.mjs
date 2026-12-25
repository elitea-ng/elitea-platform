#!/usr/bin/env node
// The schema that sqlc reads is the schema AFTER the switch to GUIDs (ADR-0068).
//
// services/elitea-main/internal/db/schema/*.sql is a hand-written projection of the
// deployed tables, written for sqlc only. Keeping a second, post-switch copy by hand
// would drift, so this script derives it from the one list the switch itself reads,
// services/elitea-main/migrations/id_columns.json:
//
//   - a column of the list that "moves" and is an integer, a bigint or an array of
//     them becomes uuid (uuid[]), its DEFAULT of a number goes, and
//   - the id of an object table (chat, agent, agent version, toolkit, skill, skill
//     version, project, agent team) becomes "uuid PRIMARY KEY DEFAULT gen_random_uuid()",
//     and its "uuid" column goes, exactly as the switch does it (guidswitch/convert.go),
//   - sqlc.yaml gets one override for each such column, so that the generated Go code
//     uses the libs/go/objectids type of the column's object and not pgtype.UUID.
//
// usage: node scripts/guid-switch/sqlc-schema.mjs [--check]
// It is idempotent. --check changes nothing and fails when a file would change; CI runs it.
import { readFileSync, writeFileSync, readdirSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..');
const main = join(root, 'services', 'elitea-main');
const schemaDir = join(main, 'internal', 'db', 'schema');
const yamlPath = join(main, 'sqlc.yaml');
const entries = JSON.parse(readFileSync(join(main, 'migrations', 'id_columns.json'), 'utf8'));

const GO_TYPES = {
  project: 'ProjectID',
  chat: 'ConversationID',
  agent: 'ApplicationID',
  agent_version: 'ApplicationVersionID',
  toolkit: 'ToolkitID',
  skill: 'SkillID',
  skill_version: 'SkillVersionID',
  agent_team: 'AgentTeamID',
  user: 'UserID',
  role: 'RoleID',
  project_role: 'RoleID',
  scope: 'ScopeID',
  group: 'GroupID',
  token: 'TokenID',
  configuration: 'ConfigurationID',
  project_folder: 'FolderID',
  scim_client: 'ScimClientID',
  scim_group_binding: 'ScimGroupID',
  message_group: 'MessageID',
  participant: 'ParticipantID',
  chat_folder: 'FolderID',
  release: 'ReleaseID',
  listing: 'ListingID',
  bucket: 'BucketID',
  notification: 'NotificationID',
};
const goType = (object) => GO_TYPES[object] ?? 'ObjectID';

// Tables that hold objects: the id is the GUID, and the old uuid column goes.
const OBJECT_TABLES = new Set([
  'chat_conversations', 'applications', 'application_versions', 'elitea_tools', 'skills', 'skill_versions',
  'centry.project', 'elitea_chat.agent_teams', 'configuration', 'centry.social_pins',
  'chat_participants', 'chat_conversation_folders', 'chat_message_group', 'chat_message_items', 'chat_message_trace_step',
  'chat_message_feedback', 'chat_canvas_versions', 'chat_message_context_view_frames',
  'centry.project_quota', 'centry.statistic', 'centry.notifications', 'elitea_storage.buckets', 'elitea_storage.objects',
]);

const moves = new Map();
for (const e of entries) {
  // keep-number: the column keeps its number, a new column beside it holds the GUID.
  if (e.decision === 'moves' && e.on_deleted !== 'keep-number' && !e.path) moves.set(`${e.scope}|${e.table}|${e.column}`, e);
}
// The projection names a table the way the social plugin did; the list names it as the
// platform does. Same columns, same decision.
const ALIASES = { 'project|social_folder_items|entity_id': 'project|project_folder_items|entity_id' };
for (const [alias, real] of Object.entries(ALIASES)) {
  if (moves.has(real)) moves.set(alias, moves.get(real));
}

const INT = /^(serial|bigserial|integer|bigint|int|int4|int8|smallint)(\[\])?(?=[\s,]|$)/i;
const NOT_COLUMN = /^(PRIMARY|UNIQUE|FOREIGN|CHECK|CONSTRAINT|EXCLUDE|LIKE)\b/i;
const overrides = []; // { schema, table, column, type, nullable, slice }
const problems = [];

function convertFile(text, file) {
  const out = [];
  let table = null; // { name, scope }
  for (const line of text.split('\n')) {
    const open = /^CREATE TABLE (?:IF NOT EXISTS )?(\S+) \($/.exec(line);
    if (open) {
      const name = open[1];
      table = { name, scope: name.includes('.') ? 'shared' : 'project' };
      out.push(line);
      continue;
    }
    if (table && /^\);/.test(line)) {
      table = null;
      out.push(line);
      continue;
    }
    if (!table) {
      out.push(line);
      continue;
    }
    const col = /^(\s+)([a-z_][a-z0-9_]*)\s+(.*)$/.exec(line);
    if (!col || NOT_COLUMN.test(col[2] + ' ')) {
      out.push(line);
      continue;
    }
    const [, indent, name, rest] = col;
    const isObjectTable = OBJECT_TABLES.has(table.name);
    if (isObjectTable && name === 'uuid' && /^uuid\b/.test(rest)) continue; // the switch drops it
    const entry = moves.get(`${table.scope}|${table.name}|${name}`);
    if (!entry) {
      out.push(line);
      continue;
    }
    const m = INT.exec(rest);
    const already = /^uuid(\[\])?(?=[\s,]|$)/.exec(rest);
    if (!m && !already) {
      out.push(line); // text, varchar: the column keeps its type and holds the GUID as text
      continue;
    }
    const array = Boolean((m ?? already)[2] ?? already?.[1]);
    let tail = rest.slice((m ?? already)[0].length);
    const own = isObjectTable && name === 'id';
    tail = tail.replace(/\s+DEFAULT\s+(-?\d+|nextval\([^)]*\))/i, '');
    if (own) {
      tail = tail.replace(/\s+DEFAULT\s+gen_random_uuid\(\)/i, '');
      tail = /PRIMARY KEY/i.test(tail) ? tail.replace(/PRIMARY KEY/i, 'PRIMARY KEY DEFAULT gen_random_uuid()') : ` DEFAULT gen_random_uuid()${tail}`;
    }
    if (/\bCHECK\b/i.test(tail)) problems.push(`${file}: ${table.name}.${name} has an inline CHECK that may compute with a number: ${line.trim()}`);
    const nullable = !/NOT NULL|PRIMARY KEY/i.test(tail);
    const schema = table.name.includes('.') ? table.name.split('.')[0] : 'public';
    const rel = table.name.includes('.') ? table.name.split('.')[1] : table.name;
    overrides.push({ schema, table: rel, column: name, type: goType(entry.object), nullable, slice: array });
    out.push(`${indent}${name} uuid${array ? '[]' : ''}${tail}`);
  }
  return out.join('\n');
}

function overrideYaml() {
  const seen = new Set();
  const lines = [];
  for (const o of overrides.sort((a, b) => `${a.schema}.${a.table}.${a.column}`.localeCompare(`${b.schema}.${b.table}.${b.column}`))) {
    const key = `${o.schema}.${o.table}.${o.column}`;
    if (seen.has(key)) continue;
    seen.add(key);
    const flags = `${o.slice ? ', slice: true' : ''}${o.nullable && !o.slice ? ', pointer: true' : ''}`;
    lines.push(`          - column: "${key}"`);
    lines.push(`            go_type: { import: "github.com/elitea-ng/elitea-platform/libs/go/objectids", package: "objectids", type: "${o.type}"${flags} }`);
  }
  return lines.join('\n');
}

const BEGIN = '        # BEGIN generated by scripts/guid-switch/sqlc-schema.mjs: do not edit by hand';
const END = '        # END generated';
const check = process.argv.includes('--check');
let changed = 0;
const files = readdirSync(schemaDir).filter((f) => f.endsWith('.sql')).sort();
const results = files.map((f) => {
  const old = readFileSync(join(schemaDir, f), 'utf8');
  return { path: join(schemaDir, f), old, next: convertFile(old, f) };
});
let yaml = readFileSync(yamlPath, 'utf8');
const block = `${BEGIN}\n        overrides:\n${overrideYaml()}\n${END}`;
if (yaml.includes(BEGIN)) {
  yaml = yaml.slice(0, yaml.indexOf(BEGIN)) + block + yaml.slice(yaml.indexOf(END) + END.length);
} else {
  yaml = yaml.replace(/\s*$/, '\n') + block + '\n';
}
results.push({ path: yamlPath, old: readFileSync(yamlPath, 'utf8'), next: yaml });
for (const r of results) {
  if (r.old === r.next) continue;
  changed += 1;
  if (check) console.error(`would change: ${r.path}`);
  else writeFileSync(r.path, r.next);
}
for (const p of problems) console.error(`check by hand: ${p}`);
console.log(`${overrides.length} columns are uuid in the schema sqlc reads; ${changed} file(s) ${check ? 'would change' : 'written'}`);
if (check && changed > 0) {
  console.error('run: node scripts/guid-switch/sqlc-schema.mjs');
  process.exit(1);
}
