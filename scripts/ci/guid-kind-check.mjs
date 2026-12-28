// The generic check of the GUID switch (ADR-0068, Amendment 3, story #4687): for every
// kind in kindTable (kinds.go, read through guid-kinds.mjs) it compares what the
// database held before the switch with what it holds after, and with the mapping of
// old numbers. A kind that is added to the table is checked at once, without a line
// of code here, and a kind that nobody seeded fails the rehearsal.
//
// Before the switch, for each kind: how many tables hold it, how many rows, and the
// sum of the old numbers (id). After it: the rows, how many id columns are of type
// uuid, how many ids are the nil GUID, and, for a kind that keeps its number in seq,
// the sum of seq and the rows that have none. The mapping (elitea_audit.guid_number_map
// or the mapping file) must hold exactly as many rows per kind as the table had, with
// the same sum of old numbers.

import { activeKinds, splitTable } from "./guid-kinds.mjs";
import { UNSEEDABLE } from "./guid-kind-seed.mjs";

/** Kinds that the mapping holds and kindTable does not list (a version of a Marketplace listing). */
export const EXTRA_MAP_KINDS = Object.freeze(["listing_version"]);

const PROJECT_SCHEMAS = "^p_([0-9]+|[0-9a-f]{32})$";
const NIL = "00000000-0000-0000-0000-000000000000";

const quote = (text) => `'${text.replaceAll("'", "''")}'`;

/** The VALUES list that names the tables of every kind: (kind, schema pattern, table, parent?). */
function tableList(kinds) {
  return activeKinds(kinds)
    .map((k) => {
      const { schema, table } = splitTable(k);
      return `(${quote(k.name)}, ${quote(schema === null ? PROJECT_SCHEMAS : `^${schema}$`)}, ${quote(table)})`;
    })
    .join(",\n  ");
}

// skipSchemas: schemas that are no project of the old release (the hidden project of the
// admin assistant, which the first start of the new release makes), so a count of the
// tables of a kind is the count of the old projects' tables. They are checked on their own
// (guid-hidden-project.mjs).
const FROM_TABLES = (kinds, skipSchemas = []) => `
FROM (VALUES
  ${tableList(kinds)}
) AS v(kind, ns, rel)
LEFT JOIN pg_namespace n ON n.nspname ~ v.ns${skipSchemas.length ? ` AND n.nspname <> ALL (ARRAY[${skipSchemas.map(quote).join(", ")}]::text[])` : ""}
LEFT JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = v.rel AND c.relkind IN ('r', 'p')`;

/** One line per kind before the switch: kind|tables|rows|sum of id. */
export function beforeSql(kinds) {
  return `SELECT kind || '|' || count(oid) || '|' || coalesce(sum((x)[1]::text::numeric), 0) || '|' || coalesce(sum((x)[2]::text::numeric), 0)
FROM (
  SELECT v.kind, c.oid,
         CASE WHEN c.oid IS NULL THEN NULL ELSE
           xpath('/row/*/text()', query_to_xml(format('select count(*) as c, coalesce(sum(id), 0) as s from %I.%I', n.nspname, c.relname), false, true, '')) END AS x
  ${FROM_TABLES(kinds)}
) q GROUP BY kind ORDER BY kind`;
}

/** One line per kind after the switch: kind|tables|rows|uuid id columns|nil ids|sum of seq|rows without seq|tables with seq. */
export function afterSql(kinds, { skipSchemas = [] } = {}) {
  return `SELECT kind || '|' || count(oid) || '|' || coalesce(sum((x)[1]::text::numeric), 0) || '|' || count(oid) FILTER (WHERE idtype = 'uuid') || '|' || coalesce(sum((x)[2]::text::numeric), 0)
       || '|' || coalesce(sum((x)[3]::text::numeric), 0) || '|' || coalesce(sum((x)[4]::text::numeric), 0) || '|' || count(oid) FILTER (WHERE hasseq)
FROM (
  SELECT t.kind, t.oid, t.idtype, t.hasseq,
         CASE WHEN t.oid IS NULL THEN NULL ELSE xpath('/row/*/text()', query_to_xml(
           format('select count(*) as c, count(*) filter (where id::text = %L) as nil, %s as s, %s as sn from %I.%I', '${NIL}',
                  CASE WHEN t.hasseq THEN 'coalesce(sum(seq), 0)' ELSE '0' END,
                  CASE WHEN t.hasseq THEN 'count(*) filter (where seq is null)' ELSE '0' END, t.nspname, t.relname), false, true, '')) END AS x
  FROM (
    SELECT v.kind, c.oid, n.nspname, c.relname,
           (SELECT a.atttypid::regtype::text FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'id' AND NOT a.attisdropped) AS idtype,
           EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'seq' AND NOT a.attisdropped) AS hasseq
    ${FROM_TABLES(kinds, skipSchemas).replaceAll("\n", "\n    ")}
  ) t
) q GROUP BY kind ORDER BY kind`;
}

/** One line per kind of the mapping table: kind|rows|sum of old numbers|nil GUIDs. */
export const MAPPING_SQL = `SELECT kind || '|' || count(*) || '|' || coalesce(sum(old_number), 0) || '|' || count(*) FILTER (WHERE guid = '${NIL}'::uuid)
FROM elitea_audit.guid_number_map GROUP BY kind ORDER BY kind`;

const lines = (text) => text.split("\n").map((l) => l.trim()).filter(Boolean);

export function parseBefore(text) {
  const out = {};
  for (const line of lines(text)) {
    const [kind, tables, rows, idsum] = line.split("|");
    out[kind] = { tables: Number(tables), rows: Number(rows), idsum: Number(idsum) };
  }
  return out;
}

export function parseAfter(text) {
  const out = {};
  for (const line of lines(text)) {
    const [kind, tables, rows, uuidTables, nil, seqsum, seqNull, seqTables] = line.split("|");
    out[kind] = { tables: Number(tables), rows: Number(rows), uuidTables: Number(uuidTables), nil: Number(nil), seqsum: Number(seqsum), seqNull: Number(seqNull), seqTables: Number(seqTables) };
  }
  return out;
}

export function parseMapping(text) {
  const out = {};
  for (const line of lines(text)) {
    const [kind, rows, sum, nil] = line.split("|");
    out[kind] = { rows: Number(rows), sum: Number(sum), nil: Number(nil) };
  }
  return out;
}

/** The same counts from the mapping file of the switch (CSV rows: kind, project, old number, guid, ...). */
export function mappingFromRows(rows) {
  const out = {};
  for (const r of rows) {
    const m = (out[r.kind] ??= { rows: 0, sum: 0, nil: 0 });
    m.rows += 1;
    m.sum += r.old;
    if (r.guid === NIL) m.nil += 1;
  }
  return out;
}

/**
 * What is wrong, as sentences, and what was not checked and why.
 *   requireRows   every kind that has a table must have been seeded (the rehearsal)
 *   rowChanges    kinds whose row count may change, with the reason
 *   rowsMayGrow   the platform has run since the conversion (a leg that opens it): a table may hold
 *                 more rows than before, never fewer; the numbers in seq of a table that grew are not
 *                 compared (the new rows have numbers of their own). The mapping may hold more too:
 *                 the migrations of the new release add rows before the conversion
 *   dropped       {kind: {rows, idsum}}: rows that the conversion removes on purpose. They are in
 *                 the mapping and not in the converted table
 */
export function kindProblems(kinds, { before, after, mapping, requireRows = false, rowChanges = {}, rowsMayGrow = false, dropped = {} }) {
  const problems = [];
  const notChecked = [];
  const mapped = new Set();
  for (const k of activeKinds(kinds)) {
    const b = before[k.name];
    if (!b || b.tables === 0) {
      notChecked.push(`${k.name}: no table in the database before the switch`);
      continue;
    }
    if (requireRows && b.rows === 0 && !(k.name in UNSEEDABLE)) problems.push(`${k.name}: the seed wrote no row`);
    const a = after[k.name];
    if (!a || a.tables === 0) {
      problems.push(`${k.name}: the table is gone after the switch`);
      continue;
    }
    const gone = dropped[k.name] ?? { rows: 0, idsum: 0 };
    const wantRows = (rowChanges[k.name] ?? b.rows) - gone.rows;
    const grown = rowsMayGrow && a.rows > wantRows;
    if (a.rows !== wantRows && !grown) problems.push(`${k.name}: ${a.rows} rows after the switch, ${wantRows} before`);
    if (a.tables !== b.tables) problems.push(`${k.name}: ${a.tables} tables after the switch, ${b.tables} before`);
    if (a.uuidTables !== a.tables) problems.push(`${k.name}: the id column is a uuid in ${a.uuidTables} of ${a.tables} tables`);
    if (a.nil !== 0) problems.push(`${k.name}: ${a.nil} rows have the nil GUID`);
    if (k.keepSeq) {
      if (a.seqTables !== a.tables) problems.push(`${k.name}: seq is missing in ${a.tables - a.seqTables} of ${a.tables} tables`);
      else if (a.seqNull !== 0) problems.push(`${k.name}: ${a.seqNull} rows have no seq`);
      else if (a.seqsum !== b.idsum - gone.idsum && !grown) problems.push(`${k.name}: the numbers in seq add up to ${a.seqsum}, the old ids to ${b.idsum - gone.idsum}`);
    }
    if (k.inMap && !k.parent) {
      mapped.add(k.name);
      const m = mapping[k.name] ?? { rows: 0, sum: 0, nil: 0 };
      if (m.rows !== b.rows && !(rowsMayGrow && m.rows > b.rows)) problems.push(`${k.name}: the mapping has ${m.rows} rows, the table had ${b.rows}`);
      else if (m.rows === b.rows && m.sum !== b.idsum) problems.push(`${k.name}: the old numbers of the mapping add up to ${m.sum}, those of the table to ${b.idsum}`);
      if (m.nil !== 0) problems.push(`${k.name}: ${m.nil} mapping rows have the nil GUID`);
    }
  }
  for (const kind of Object.keys(mapping)) {
    if (!mapped.has(kind) && !EXTRA_MAP_KINDS.includes(kind) && !notChecked.some((n) => n.startsWith(`${kind}:`)) && !activeKinds(kinds).some((k) => k.name === kind && !k.inMap)) {
      problems.push(`the mapping holds the kind ${kind}, which kindTable does not list as a mapped kind`);
    }
  }
  return { problems, notChecked };
}

/** A short line for a report: how many kinds were checked, which were not. */
export function kindSummary(kinds, before, notChecked) {
  const checked = activeKinds(kinds).filter((k) => before[k.name] && before[k.name].tables > 0);
  const withRows = checked.filter((k) => before[k.name].rows > 0);
  return `${withRows.length} kinds with rows of ${checked.length} that have a table, of ${activeKinds(kinds).length} in kindTable; not checked: ${notChecked.length ? notChecked.join("; ") : "none"}`;
}
