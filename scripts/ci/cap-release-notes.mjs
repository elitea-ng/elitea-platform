#!/usr/bin/env node
// Keeps a release body under GitHub's limit.
//
// WHY. GitHub refuses a release whose body is over 125,000 characters
// ("body is too long", HTTP 422). The nightly notes list every releasable
// commit since the last stable tag; on 2026-12-13 (run 49130473382) 317
// commits since v7.10.0 went past the limit and no nightly was cut.
//
// WHAT IT DOES. A body within the budget is printed unchanged. A longer one is
// cut at the last whole line that fits, and a closing line says how many lines
// were left out and where the full list is (the compare view between the two
// tags). The budget, 100,000 by default, leaves room for the sections later
// jobs append to the same body (desktop downloads, blueprints).
// .releaserc.json `releaseBodyTemplate` applies the same budget to the stable
// release; the test holds the two to one number.
//
//   node scripts/ci/cap-release-notes.mjs <notes-file> [--compare <url>]
//
// Rewrites <notes-file> in place and prints `capped=<true|false>`.

import fs from "node:fs";
import { fileURLToPath } from "node:url";

/** GitHub's hard limit for a release body, in characters. */
export const GITHUB_LIMIT = 125000;
/** The budget for the notes themselves: the rest is for appended sections. */
export const BUDGET = 100000;

/** The closing line of a cut body. */
export function tail(omitted, compare) {
  const where = compare ? `the full list: ${compare}` : "the full list is the compare view between this tag and the last release";
  return `\n\n_…and ${omitted} more line(s), left out to keep these notes under GitHub's release size limit; ${where}_\n`;
}

/**
 * `body` unchanged when it fits `budget`; otherwise its longest prefix of
 * whole lines that fits together with the closing line. Characters are
 * counted as GitHub counts them, in UTF-16 code units (String length).
 */
export function cap(body, { budget = BUDGET, compare = "" } = {}) {
  const text = String(body ?? "");
  if (text.length <= budget) return { body: text, capped: false };
  const lines = text.split("\n");
  // The closing line's length depends on the omitted count; size it for the
  // worst case (every line omitted) so the result never goes over.
  const reserve = tail(lines.length, compare).length;
  let used = 0;
  let kept = 0;
  for (const line of lines) {
    const next = used + line.length + (kept > 0 ? 1 : 0);
    if (next + reserve > budget) break;
    used = next;
    kept += 1;
  }
  const head = lines.slice(0, kept).join("\n").replace(/\s+$/, "");
  const omitted = lines.slice(kept).filter((l) => l.trim() !== "").length;
  return { body: `${head}${tail(omitted, compare)}`, capped: true };
}

function main(argv) {
  const file = argv[0];
  const at = argv.indexOf("--compare");
  const compare = at >= 0 ? argv[at + 1] || "" : "";
  if (!file || file.startsWith("--")) throw new Error("usage: cap-release-notes.mjs <notes-file> [--compare <url>]");
  const result = cap(fs.readFileSync(file, "utf8"), { compare });
  fs.writeFileSync(file, result.body);
  console.log(`capped=${result.capped}`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  try {
    main(process.argv.slice(2));
  } catch (err) {
    console.error(`::error::${err.message}`);
    process.exit(1);
  }
}
