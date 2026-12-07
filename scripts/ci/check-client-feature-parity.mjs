#!/usr/bin/env node
// The client feature-parity table (docs/client-feature-parity.md) is well formed.
//
// The table is how new work lands on web, desktop and mobile together: each
// feature row states, for each client, `shipped`, `planned (#<issue>)` or
// `n-a: <reason>`. This gate holds the shape, not the truth of each cell:
//
//   1. The `## Features` section has a table whose header is exactly
//      Feature | Web | Desktop | Mobile | Notes.
//   2. Every row has a status for all three clients, in one of the three forms.
//      `planned` names an issue; `n-a` gives a reason.
//   3. No feature name repeats.
//   4. The table has at least MINIMUM_ROWS rows. A table that parses to nothing
//      must fail: "no row found, therefore no bad row" is not a pass.
//
// It also holds the rows that ADR-0058 (security signals) promises, so a notice
// kind added later cannot ship on one client only (issue 2427):
//
//   5. Every kind of the `BlockedNotice.kind` enum in
//      services/elitea-main/api/openapi/v2.yaml has a row named
//      `Blocked notice: <kind>`, and that row is `shipped` on all three
//      clients. The kinds are read from the spec, so a kind added there fails
//      this check until its row exists. If the enum cannot be read, the check
//      fails: "no kind found, therefore no missing row" is not a pass.
//   6. The five other client-visible features of the ADR each have a row
//      (FEATURE_ROWS; a row matches when its name starts with the listed
//      name). These rows may be `planned (#<issue>)`: their stories land in
//      later phases (E3, E5, E8, E9), so only the notice rows must be
//      `shipped`. An `n-a` cell still needs its reason (rule 2).
//
// Standard library only, so the job installs nothing for it.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const SELF = fileURLToPath(import.meta.url);
const REPOSITORY_ROOT = path.resolve(path.dirname(SELF), "..", "..");
export const TABLE_PATH = "docs/client-feature-parity.md";
export const SPEC_PATH = "services/elitea-main/api/openapi/v2.yaml";
export const NOTICE_ROW_PREFIX = "Blocked notice: ";

/** The other client-visible features of ADR-0058; each needs a row. */
export const FEATURE_ROWS = [
  "Image host allowlist",
  "Support reference in error messages",
  "Client telemetry and its consent control",
  "Security notification deep link",
  "Content security policy reporting",
];

export const HEADER = ["Feature", "Web", "Desktop", "Mobile", "Notes"];
export const PLATFORMS = ["Web", "Desktop", "Mobile"];
export const MINIMUM_ROWS = 10;

const STATUS = [/^shipped$/, /^planned \(#[1-9]\d*\)$/, /^n-a: \S.*$/];

/** The length of the run of backticks that starts at `at`. */
function backtickRun(text, at) {
  let end = at;
  while (text[end] === "`") end++;
  return end - at;
}

/** Does a run of exactly `length` backticks start somewhere after `from`? */
function hasClosingRun(text, from, length) {
  for (let i = from; i < text.length; ) {
    if (text[i] !== "`") {
      i += text[i] === "\\" ? 2 : 1;
      continue;
    }
    const run = backtickRun(text, i);
    if (run === length) return true;
    i += run;
  }
  return false;
}

/**
 * Splits one markdown table line into its trimmed cells.
 *
 * A pipe separates cells unless it is escaped (`\|`) or inside a code span
 * (`` `a|b` ``): both are cell text, kept as written. A backtick run with no
 * closing run of the same length opens no span, as in CommonMark.
 */
export function cells(line) {
  const text = line.trim();
  const out = [];
  let cell = "";
  let span = 0; // the length of the open code span's backtick run; 0 outside one
  let endedOnPipe = false;
  for (let i = 0; i < text.length; ) {
    const ch = text[i];
    endedOnPipe = false;
    if (ch === "\\" && i + 1 < text.length) {
      cell += text.slice(i, i + 2);
      i += 2;
    } else if (ch === "`") {
      const run = backtickRun(text, i);
      if (span === 0 ? hasClosingRun(text, i + run, run) : run === span) span = span === 0 ? run : 0;
      cell += text.slice(i, i + run);
      i += run;
    } else if (ch === "|" && span === 0) {
      out.push(cell);
      cell = "";
      endedOnPipe = true;
      i++;
    } else {
      cell += ch;
      i++;
    }
  }
  if (!endedOnPipe) out.push(cell);
  if (text.startsWith("|")) out.shift();
  return out.map((value) => value.trim());
}

/** Is `value` a valid status cell? */
export function isStatus(value) {
  return STATUS.some((re) => re.test(value));
}

/**
 * Checks the table text.
 *
 * @param {string} markdown the whole document
 * @returns {{ok: boolean, rows: number, failures: string[], table: string[][]}} `table` holds the parsed rows that have five cells
 */
export function checkParityTable(markdown) {
  const failures = [];
  const lines = markdown.split(/\r?\n/);
  const start = lines.findIndex((line) => line.trim() === "## Features");
  if (start === -1) {
    return { ok: false, rows: 0, failures: ["no `## Features` section"], table: [] };
  }
  let i = start + 1;
  while (i < lines.length && !lines[i].trim().startsWith("|")) {
    if (lines[i].startsWith("## ")) break;
    i++;
  }
  if (i >= lines.length || !lines[i].trim().startsWith("|")) {
    return { ok: false, rows: 0, failures: ["the `## Features` section has no table"], table: [] };
  }
  const header = cells(lines[i]);
  if (header.join("|") !== HEADER.join("|")) {
    failures.push(`the header must be | ${HEADER.join(" | ")} |, found | ${header.join(" | ")} |`);
  }
  const separator = lines[i + 1] === undefined ? [] : cells(lines[i + 1]);
  if (separator.length !== HEADER.length || !separator.every((cell) => /^:?-{3,}:?$/.test(cell))) {
    failures.push("the header must be followed by a separator row with one cell per column");
  }
  const seen = new Set();
  const table = [];
  let rows = 0;
  for (let n = i + 2; n < lines.length && lines[n].trim().startsWith("|"); n++) {
    rows++;
    const lineNo = n + 1;
    const row = cells(lines[n]);
    if (row.length !== HEADER.length) {
      failures.push(`line ${lineNo}: ${row.length} cells, expected ${HEADER.length}`);
      continue;
    }
    table.push(row);
    const [feature] = row;
    if (feature === "") failures.push(`line ${lineNo}: the feature name is empty`);
    else if (seen.has(feature)) failures.push(`line ${lineNo}: "${feature}" repeats`);
    seen.add(feature);
    PLATFORMS.forEach((platform, index) => {
      const value = row[index + 1];
      if (isStatus(value)) return;
      let why = "use shipped, planned (#<issue>) or n-a: <reason>";
      if (value === "") why = "the status is missing";
      else if (/^planned\b/.test(value)) why = "planned must name its issue: planned (#<issue>)";
      else if (/^n-?a\b/i.test(value)) why = "n-a must give a reason: n-a: <reason>";
      failures.push(`line ${lineNo}: "${feature}" ${platform} is "${value}": ${why}`);
    });
  }
  if (rows < MINIMUM_ROWS) {
    failures.push(`the table has ${rows} rows, fewer than the floor of ${MINIMUM_ROWS}: did the table stop parsing?`);
  }
  return { ok: failures.length === 0, rows, failures, table };
}

/**
 * Reads the kinds of `BlockedNotice.kind` from the OpenAPI text.
 *
 * A narrow text extraction (the script is standard library only): find the
 * `BlockedNotice:` schema key, then inside its block the `kind:` property and
 * its `enum`, flow style (`[a, b]`, on one line or several) or block style
 * (`- a` items). Indentation is read relative to each key, so a reindented
 * spec still reads. Throws when any step finds nothing, so a moved or
 * reshaped schema fails the check instead of passing it.
 *
 * @param {string} yaml the whole v2.yaml
 * @returns {string[]}
 */
export function readNoticeKinds(yaml) {
  const lines = yaml.split(/\r?\n/);
  const indentOf = (line) => /^ */.exec(line)[0].length;
  const blank = (line) => line.trim() === "" || line.trim().startsWith("#");
  // The lines below `header` that are indented deeper than it.
  const childrenOf = (from, indent) => {
    let to = from + 1;
    while (to < lines.length && (blank(lines[to]) || indentOf(lines[to]) > indent)) to++;
    return [from + 1, to];
  };
  const start = lines.findIndex((line) => /^\s*BlockedNotice:\s*$/.test(line));
  if (start === -1) throw new Error("no `BlockedNotice` schema under components.schemas");
  const [from, to] = childrenOf(start, indentOf(lines[start]));
  let kindAt = -1;
  for (let i = from; i < to; i++) {
    if (/^\s*kind:\s*$/.test(lines[i])) {
      kindAt = i;
      break;
    }
  }
  if (kindAt === -1) throw new Error("`BlockedNotice` has no `kind` property");
  const [kFrom, kTo] = childrenOf(kindAt, indentOf(lines[kindAt]));
  let kinds;
  for (let i = kFrom; i < kTo && kinds === undefined; i++) {
    const match = /^(\s*)enum:\s*(.*)$/.exec(lines[i]);
    if (!match) continue;
    const rest = match[2].trim();
    if (rest.startsWith("[")) {
      // A flow list, possibly over several lines.
      let flow = rest;
      for (let j = i + 1; !flow.includes("]") && j < kTo; j++) flow += ` ${lines[j].trim()}`;
      const inner = /^\[([^\]]*)\]/.exec(flow);
      if (!inner) throw new Error("`BlockedNotice.kind` has an unterminated `enum: [...]`");
      kinds = inner[1].split(",");
    } else if (rest === "") {
      // A block list: `- kind` items indented under `enum:`.
      kinds = [];
      for (let j = i + 1; j < kTo && (blank(lines[j]) || indentOf(lines[j]) >= match[1].length); j++) {
        const item = /^\s*-\s*(.*)$/.exec(lines[j]);
        if (item) kinds.push(item[1]);
        else if (!blank(lines[j])) break;
      }
    } else {
      throw new Error(`\`BlockedNotice.kind\` has an enum this checker cannot read: ${rest}`);
    }
  }
  if (kinds === undefined) throw new Error("`BlockedNotice.kind` has no `enum`");
  kinds = kinds.map((kind) => kind.replace(/\s+#.*$/, "").trim().replace(/^['"]|['"]$/g, "")).filter(Boolean);
  if (kinds.length === 0) throw new Error("`BlockedNotice.kind` has an empty enum");
  if (kinds.some((kind) => !/^[a-z][a-z0-9_]*$/.test(kind))) throw new Error(`\`BlockedNotice.kind\` has a kind that is not snake_case: ${kinds.join(", ")}`);
  return kinds;
}

/**
 * Checks the rows ADR-0058 promises (rules 5 and 6 of the header).
 *
 * @param {string} markdown the whole document
 * @param {string[]} kinds the `BlockedNotice.kind` enum; empty or missing fails
 * @returns {{ok: boolean, failures: string[]}}
 */
export function checkSecuritySignalRows(markdown, kinds) {
  if (!Array.isArray(kinds) || kinds.length === 0) {
    return { ok: false, failures: ["no blocked notice kind was read from the spec: the check fails closed"] };
  }
  const { table } = checkParityTable(markdown);
  const failures = [];
  for (const kind of kinds) {
    const name = `${NOTICE_ROW_PREFIX}${kind}`;
    const row = table.find((cellsOfRow) => cellsOfRow[0] === name);
    if (!row) {
      failures.push(`no row "${name}": every BlockedNotice kind in ${SPEC_PATH} needs one`);
      continue;
    }
    PLATFORMS.forEach((platform, index) => {
      if (row[index + 1] !== "shipped") {
        failures.push(`"${name}" ${platform} is "${row[index + 1]}": a blocked notice kind must be shipped on all three clients`);
      }
    });
  }
  for (const feature of FEATURE_ROWS) {
    if (!table.some((cellsOfRow) => cellsOfRow[0].startsWith(feature))) {
      failures.push(`no row for the ADR-0058 feature "${feature}" (a row whose name starts with it)`);
    }
  }
  return { ok: failures.length === 0, failures };
}

function main() {
  const file = path.join(REPOSITORY_ROOT, TABLE_PATH);
  let markdown;
  try {
    markdown = fs.readFileSync(file, "utf8");
  } catch (error) {
    console.error(`check-client-feature-parity: cannot read ${TABLE_PATH}: ${error.message}`);
    return 1;
  }
  const result = checkParityTable(markdown);
  let kinds = [];
  try {
    kinds = readNoticeKinds(fs.readFileSync(path.join(REPOSITORY_ROOT, SPEC_PATH), "utf8"));
  } catch (error) {
    result.failures.push(`cannot read the BlockedNotice kinds from ${SPEC_PATH}: ${error.message}`);
  }
  const adr = checkSecuritySignalRows(markdown, kinds);
  const failures = [...result.failures, ...adr.failures];
  if (failures.length > 0) {
    console.error(`check-client-feature-parity: FAIL (${TABLE_PATH})`);
    for (const failure of failures) console.error(`  ${failure}`);
    return 1;
  }
  console.log(
    `check-client-feature-parity: OK: ${result.rows} features, each with a status for ${PLATFORMS.join(", ")}; ` +
      `${kinds.length} blocked notice kinds shipped on all three; ${FEATURE_ROWS.length} ADR-0058 feature rows present.`,
  );
  return 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === SELF) process.exitCode = main();
