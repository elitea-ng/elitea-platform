#!/usr/bin/env node
/*
Prunes the OCSF 1.1.0 schema export to schema.json in this directory.

    curl -sS -o /tmp/ocsf-1.1.0.json 'https://schema.ocsf.io/1.1.0/export/schema'
    node libs/jsonschema/audit/v1/ocsf/1.1.0/prune.mjs /tmp/ocsf-1.1.0.json

The export is the OCSF schema server's own JSON shape and carries the
attributes of every profile. The vendored copy applies no profile (the
receivers read the core classes): every attribute that a profile adds
(its "profile" is set, such as cloud or datetime) is dropped. The server's
own no-profile export (`?profiles=`) is not used because it also drops the
core attributes whose "profile" is null, among them `api`, a required
attribute of API Activity. The result keeps the version, the scalar types,
the classes of the security signal class table (CLASS_UIDS) and every
object those classes reach, transitively. It drops the base event, the
dictionary, the other classes and objects, and every "description" and
"references" text: the test needs the structure, not the prose. Everything
else is the export's, unchanged. The output has sorted keys and two-space
indentation, so a re-run gives the same bytes. README.md beside this file records the source and the digest.
*/
import { readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

/** The classes the class table uses (services/elitea-main/internal/securitysignal/ocsf). */
export const CLASS_UIDS = [2004, 3002, 3003, 3004, 3005, 4001, 6003];

const DROPPED_KEYS = new Set(["description", "references"]);

/** The entity without the attributes that a profile adds. */
function withoutProfiles(entity) {
  const attributes = {};
  for (const [name, attr] of Object.entries(entity.attributes)) {
    if (!attr.profile) attributes[name] = attr;
  }
  return { ...entity, attributes };
}

function strip(value) {
  if (Array.isArray(value)) return value.map(strip);
  if (value && typeof value === "object") {
    const out = {};
    for (const key of Object.keys(value).sort()) {
      if (!DROPPED_KEYS.has(key)) out[key] = strip(value[key]);
    }
    return out;
  }
  return value;
}

/** The pruned schema of one export. */
export function prune(exported) {
  if (exported.version !== "1.1.0") {
    throw new Error(`the export is version ${exported.version}, not 1.1.0`);
  }
  const classes = {};
  const reached = new Set();
  const stack = [];
  for (const uid of CLASS_UIDS) {
    const entry = Object.entries(exported.classes).find(([, c]) => c.uid === uid);
    if (!entry) throw new Error(`the export has no class ${uid}`);
    const cls = withoutProfiles(entry[1]);
    classes[entry[0]] = cls;
    for (const attr of Object.values(cls.attributes)) {
      if (attr.object_type) stack.push(attr.object_type);
    }
  }
  while (stack.length > 0) {
    const name = stack.pop();
    if (reached.has(name)) continue;
    if (!exported.objects[name]) throw new Error(`the export has no object ${name}`);
    const object = withoutProfiles(exported.objects[name]);
    reached.add(name);
    for (const attr of Object.values(object.attributes)) {
      if (attr.object_type) stack.push(attr.object_type);
    }
  }
  const objects = {};
  for (const name of [...reached].sort()) objects[name] = withoutProfiles(exported.objects[name]);
  return strip({ version: exported.version, types: exported.types, classes, objects });
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const source = process.argv[2];
  if (!source) {
    console.error("usage: node prune.mjs <export.json>");
    process.exit(2);
  }
  const pruned = prune(JSON.parse(readFileSync(source, "utf8")));
  const target = join(dirname(fileURLToPath(import.meta.url)), "schema.json");
  writeFileSync(target, `${JSON.stringify(pruned, null, 2)}\n`);
}
