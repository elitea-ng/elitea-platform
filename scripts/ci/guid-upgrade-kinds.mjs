// The check of every kind of object on the legs that start from a released version
// (kind and Compose; 7.11.0, 8.0.0, 8.1.0 and the nightly of 8.2; ADR-0068,
// Amendment 3, story #4687).
//
// Before the upgrade the old release's database gets a row of every kind that its schema
// can hold (guid-kind-seed.mjs, tolerant: a column the release does not have is left out;
// a table it does not have or a row it refuses is skipped and reported). The counts of
// every kind are read. After the upgrade the same generic check as in the rehearsal
// compares them with the converted database and with elitea_audit.guid_number_map
// (guid-kind-check.mjs). Both functions take `sql(db, text)`, which runs a script in the
// database and returns its output, so a kind stack and a Compose stack share them.

import { PROJECT_NUMBERS_SQL, kindSeedSql, parseSeedReport } from "./guid-kind-seed.mjs";
import { MAPPING_SQL, afterSql, beforeSql, kindProblems, kindSummary, parseAfter, parseBefore, parseMapping } from "./guid-kind-check.mjs";
import { activeKinds, readKindTable } from "./guid-kinds.mjs";

/** The project numbers in the output of PROJECT_NUMBERS_SQL. */
export function projectNumbers(text) {
  return text
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => /^[0-9]+$/.test(l))
    .map(Number);
}

/** A short text for a report: the kinds, joined, cut when long. */
export function listKinds(names, max = 40) {
  if (names.length === 0) return "none";
  const text = names.join(", ");
  return text.length > 600 ? `${text.slice(0, 600)}... (${names.length} kinds)` : text;
}

/**
 * Seeds a database of a released version and reads what it holds. The result is
 * {projects, seeded, skipped, before, kinds}; `skipped` maps a kind to the reason.
 */
export function seedOldRelease(sql, { db = "elitea", kinds = readKindTable() } = {}) {
  const projects = projectNumbers(sql(db, PROJECT_NUMBERS_SQL));
  if (projects.length === 0) return { projects, seeded: [], skipped: {}, before: parseBefore(sql(db, beforeSql(kinds))), kinds };
  const out = sql(db, kindSeedSql({ projects, strict: false, report: true, seeded: 2 }));
  const { seeded, skipped } = parseSeedReport(out);
  return { projects, seeded, skipped, before: parseBefore(sql(db, beforeSql(kinds))), kinds };
}

/** The checks of the seed, written to the report. */
export function reportSeed(report, seed, release) {
  const all = activeKinds(seed.kinds).map((k) => k.name);
  const withRows = all.filter((k) => seed.before[k]?.rows > 0);
  report.check(`seed: ${release} has a project schema to put the kinds in`, seed.projects.length > 0, `projects ${seed.projects.join(", ") || "none"}`);
  // A kind that the seed says it wrote must be in its table.
  const missing = seed.seeded.filter((k) => !(seed.before[k]?.rows > 0));
  report.check(`seed: every kind that the seed wrote has rows in ${release}`, missing.length === 0, listKinds(missing));
  const noTable = all.filter((k) => !seed.before[k] || seed.before[k].tables === 0);
  report.pass(`seed: ${withRows.length} of ${all.length} kinds hold rows in ${release}`, `no table in ${release}: ${listKinds(noTable)}`);
  const refused = Object.entries(seed.skipped).filter(([k]) => !noTable.includes(k) && !(seed.before[k]?.rows > 0));
  report.pass(`seed: skipped in ${release}, with the reason`, refused.length ? refused.map(([k, why]) => `${k} (${why})`).join("; ").slice(0, 600) : "none");
}

/** After the upgrade: the generic check of every kind. */
export function checkKindsAfter(sql, seed, report, { db = "elitea", label } = {}) {
  const after = parseAfter(sql(db, afterSql(seed.kinds)));
  const mapping = parseMapping(sql(db, MAPPING_SQL));
  const found = kindProblems(seed.kinds, { before: seed.before, after, mapping, rowsMayGrow: true });
  report.check(
    `${label}: every kind that was in the old database kept its rows, has uuid ids and no nil GUID, keeps its number in seq where it should, and has all its rows in the mapping`,
    found.problems.length === 0,
    found.problems.slice(0, 4).join("; "),
  );
  report.pass(`${label}: kinds checked`, kindSummary(seed.kinds, seed.before, found.notChecked).slice(0, 700));
  return found;
}
