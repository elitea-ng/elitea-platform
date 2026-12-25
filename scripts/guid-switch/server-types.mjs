#!/usr/bin/env node
// The Go types of the generated server (ADR-0068, stories #4475 and #4684).
//
// v2.yaml says every id is a string with format uuid. oapi-codegen turns that into
// openapi_types.UUID for all of them, so a toolkit id and a project id are the same
// type. This script copies the spec and adds x-go-type to each id that
// the rules of contract-2.mjs settle, so the generated server uses libs/go/objectids:
//
//   a property (request body, response)  objectids.ProjectID, ... (a list is a slice)
//   a path or query parameter            objectids.Ref[objectids.ProjectID], ...
//
// A Ref never fails to bind: a number or other text in an address is "no GUID", which
// the handler answers like a GUID that nobody has (Ref.ID reports ok == false). A body
// property is strict: a number there fails to decode, as any text that is not a uuid
// does. v2.yaml itself is not changed, so the contract the clients read stays as it is.
//
//   node scripts/guid-switch/server-types.mjs <output.yaml>   write the copy
//   node scripts/guid-switch/server-types.mjs --report         one line per id and its Go type
//
// Then: oapi-codegen --config api/openapi/oapi-codegen.yaml <output.yaml>
// (see the openapi task in Taskfile.yml and the generated-server check in ci-go.yml).
import { readFileSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

import { SPEC_PATH, classify, collect, loadRules, snake } from './contract-2.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const YAML = createRequire(path.join(HERE, '../ci/package.json'))('yaml');
const { isMap, isScalar } = YAML;

const IMPORT = { path: 'github.com/elitea-ng/elitea-platform/libs/go/objectids', name: 'objectids' };

const KIND_TYPES = {
  project: 'ProjectID',
  agent: 'ApplicationID',
  toolkit: 'ToolkitID',
  skill: 'SkillID',
  conversation: 'ConversationID',
  team: 'AgentTeamID',
  entity: 'ObjectID',
  user: 'UserID',
  role: 'RoleID',
  message: 'MessageID',
  participant: 'ParticipantID',
  configuration: 'ConfigurationID',
  release: 'ReleaseID',
  listing: 'ListingID',
  notification: 'NotificationID',
  folder: 'FolderID',
  object: 'ObjectID',
};

/** goTypeOf: the objectids type of an id of this kind. A version is a skill version when its name or place says skill. */
export function goTypeOf(kind, name, pointer) {
  if (kind === 'version') return /skill/i.test(`${snake(name)} ${pointer}`) ? 'SkillVersionID' : 'ApplicationVersionID';
  return KIND_TYPES[kind];
}

const valueOf = (map, key) => {
  const pair = map.items.find((item) => item.key?.value === key);
  return pair?.value;
};

/** The schema that carries the uuid: the schema itself, or the items of an array of ids. */
function elementOf(schema) {
  if (isMap(schema) && valueOf(schema, 'type')?.value === 'array') {
    const items = valueOf(schema, 'items');
    return isMap(items) ? items : null;
  }
  return schema;
}

/**
 * annotate adds x-go-type to the id schemas of a parsed spec and returns what it did:
 * { done: [{ pointer, type }], unsettled: [pointer], skipped: [{ pointer, why }] }; unsettled are
 * ids that the rules do not name: a uuid of something that is not a moved object (a webhook, a run), which keeps its type..
 */
export function annotate(document, rules) {
  const done = [];
  const unsettled = [];
  const skipped = [];
  const seen = new Set();
  for (const candidate of collect(document, rules.collect)) {
    const verdict = classify(rules, { name: candidate.name, pointer: candidate.pointer });
    if (!verdict) {
      unsettled.push(candidate.pointer);
      continue;
    }
    if (verdict.decision !== 'guid') continue;
    const element = elementOf(candidate.schema);
    if (!element || !isMap(element)) {
      skipped.push({ pointer: candidate.pointer, why: 'no schema to annotate' });
      continue;
    }
    if (valueOf(element, 'format')?.value !== 'uuid') {
      skipped.push({ pointer: candidate.pointer, why: 'not a uuid string' });
      continue;
    }
    const goType = goTypeOf(verdict.kind, candidate.name, candidate.pointer);
    if (!goType) {
      skipped.push({ pointer: candidate.pointer, why: `no Go type for kind ${verdict.kind}` });
      continue;
    }
    if (seen.has(element)) continue;
    seen.add(element);
    const type = candidate.parameter ? `objectids.Ref[objectids.${goType}]` : `objectids.${goType}`;
    element.set('x-go-type', type);
    element.set('x-go-type-import', document.createNode(IMPORT));
    done.push({ pointer: candidate.pointer, type });
  }
  return { done, unsettled, skipped };
}

function main(args) {
  const report = args.includes('--report');
  const out = args.find((arg) => !arg.startsWith('--'));
  if (!report && !out) {
    console.error('usage: server-types.mjs <output.yaml> | --report');
    return 2;
  }
  const document = YAML.parseDocument(readFileSync(SPEC_PATH, 'utf8'), { keepSourceTokens: true });
  const result = annotate(document, loadRules());
  if (report) {
    for (const entry of result.done) console.log(`${entry.type}\t${entry.pointer}`);
  }
  if (args.includes('--verbose')) for (const pointer of result.unsettled) console.error(`not an id of a moved object (keeps its generated type): ${pointer}`);
  for (const entry of result.skipped) console.error(`skipped: ${entry.pointer}: ${entry.why}`);
  if (out) writeFileSync(out, document.toString({ lineWidth: 0 }));
  console.error(`${result.done.length} ids typed, ${result.unsettled.length} not settled, ${result.skipped.length} skipped`);
  return 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  process.exitCode = main(process.argv.slice(2));
}
