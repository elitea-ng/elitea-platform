// The kinds of object that the GUID switch converts, read from the Go source
// (ADR-0068, Amendment 3). The table `kindTable` in
// services/elitea-main/internal/guidswitch/kinds.go is the only list; the seed
// and the checks of the rehearsal and of the upgrade legs read it through this
// file, so a kind that is added there and is not seeded or checked fails a test.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const GUIDSWITCH_DIR = fileURLToPath(new URL("../../services/elitea-main/internal/guidswitch/", import.meta.url));

/** The string constants of the package: `KindUser = "user"`, `releasesTable = "..."`. */
export function parseConstants(sources) {
  const out = {};
  for (const text of sources) {
    for (const m of text.matchAll(/^\s*(?:const\s+)?([A-Za-z_]\w*)\s*(?:string\s*)?=\s*"([^"\n]*)"\s*(?:\/\/.*)?$/gm)) out[m[1]] = m[2];
  }
  return out;
}

const BOOLEAN_FIELDS = ["Global", "SelfScoped", "Shared", "InMap", "KeepSeq", "Stable", "Optional"];
const TEXT_FIELDS = ["Name", "Table", "ProjectColumn", "Parent", "GUIDColumn", "Waiting"];

/**
 * The entries of kindTable, as {name, global, selfScoped, table, shared, projectColumn,
 * inMap, parent, keepSeq, stable, optional, guidColumn, waiting}. A schema-qualified
 * table of a shared kind is kept as written; a table of the project schemas has no schema.
 */
export function parseKindTable(kindsSource, constants) {
  const start = kindsSource.indexOf("var kindTable = []KindSpec{");
  if (start < 0) throw new Error("kinds.go has no `var kindTable = []KindSpec{`");
  const body = kindsSource.slice(start);
  const end = body.search(/^}\s*$/m);
  if (end < 0) throw new Error("the end of kindTable was not found");
  const kinds = [];
  for (const raw of body.slice(0, end).split("\n")) {
    const line = raw.trim();
    if (!line.startsWith("{Name:")) continue;
    const inner = line.replace(/\/\/.*$/, "").trim().replace(/^\{/, "").replace(/\},?$/, "");
    const spec = {};
    for (const part of splitFields(inner)) {
      const m = /^(\w+):\s*(.+)$/.exec(part.trim());
      if (!m) throw new Error(`cannot read the field ${part} of ${line}`);
      const [, key, value] = m;
      if (BOOLEAN_FIELDS.includes(key)) {
        if (value !== "true" && value !== "false") throw new Error(`${key} of ${line} is not a boolean`);
        spec[key] = value === "true";
      } else if (TEXT_FIELDS.includes(key)) {
        spec[key] = textValue(value.trim(), constants, line);
      } else {
        throw new Error(`the field ${key} of kindTable is new: teach scripts/ci/guid-kinds.mjs about it (${line})`);
      }
    }
    kinds.push({
      name: spec.Name,
      global: Boolean(spec.Global),
      selfScoped: Boolean(spec.SelfScoped),
      table: spec.Table ?? "",
      shared: Boolean(spec.Shared),
      projectColumn: spec.ProjectColumn ?? "",
      inMap: Boolean(spec.InMap),
      parent: spec.Parent ?? "",
      keepSeq: Boolean(spec.KeepSeq),
      stable: Boolean(spec.Stable),
      optional: Boolean(spec.Optional),
      guidColumn: spec.GUIDColumn || "uuid",
      waiting: spec.Waiting ?? "",
    });
  }
  if (kinds.length < 20) throw new Error(`kindTable has ${kinds.length} entries: the reader is wrong`);
  const names = kinds.map((k) => k.name);
  const twice = names.filter((n, i) => names.indexOf(n) !== i);
  if (twice.length) throw new Error(`kindTable names ${twice.join(", ")} twice`);
  return kinds;
}

/** Splits `A: x, B: "a, b", C: true` at the commas outside quotes. */
function splitFields(text) {
  const parts = [];
  let depth = 0;
  let quoted = false;
  let current = "";
  for (const ch of text) {
    if (ch === '"') quoted = !quoted;
    if (!quoted && ch === ",") {
      parts.push(current);
      current = "";
      continue;
    }
    current += ch;
    if (!quoted && (ch === "(" || ch === "{")) depth++;
    if (!quoted && (ch === ")" || ch === "}")) depth--;
  }
  if (current.trim()) parts.push(current);
  if (depth !== 0 || quoted) throw new Error(`unbalanced entry: ${text}`);
  return parts;
}

function textValue(value, constants, line) {
  const quoted = /^"([^"]*)"$/.exec(value);
  if (quoted) return quoted[1];
  if (!(value in constants)) throw new Error(`the constant ${value} in ${line} is not a string constant of the package`);
  return constants[value];
}

/** Reads kindTable from the package directory. */
export function readKindTable(dir = GUIDSWITCH_DIR) {
  const files = fs.readdirSync(dir).filter((f) => f.endsWith(".go") && !f.endsWith("_test.go"));
  const constants = parseConstants(files.map((f) => fs.readFileSync(path.join(dir, f), "utf8")));
  return parseKindTable(fs.readFileSync(path.join(dir, "kinds.go"), "utf8"), constants);
}

/** The kinds that the switch converts now (those that wait for no story and have a table of their own). */
export function activeKinds(kinds) {
  return kinds.filter((k) => k.waiting === "");
}

/** The schema and the table of a kind in a database: shared kinds are "schema.table", the others live in a project schema. */
export function splitTable(kind) {
  if (!kind.shared) return { schema: null, table: kind.table };
  const [schema, table] = kind.table.split(".");
  return { schema, table };
}
