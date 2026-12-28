#!/usr/bin/env node
// The gate behind `buf breaking` in ci-go.yml.
//
// buf reports every wire break against the base commit. A deliberate break
// (ADR-0068: the ids of projects, agents, versions, toolkits and skills become
// GUID text in one change) is listed, finding by finding, in
// libs/proto/breaking-allowed.json. This script reads buf's JSON lines and
// fails when:
//
//   1. a finding is not in the list (a later break, or a new one in this PR);
//   2. a listed dropped field has a number that the message in the CURRENT
//      file does not reserve (a number that is free can be reused with another
//      meaning, which is the real hazard of dropping a field).
//
// An entry that matches no finding is reported as stale and does not fail: after
// the change is on the base branch buf no longer reports it, and the entry is
// harmless then (it can only match that exact finding).
//
// Usage: node scripts/ci/check-proto-breaking.mjs <buf json lines file> [libs/proto]

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const key = (f) => `${f.path}\u0000${f.type}\u0000${f.message}`;

// parseFindings reads buf's `--error-format=json` output: one object a line.
export function parseFindings(text) {
  const findings = [];
  for (const line of text.split("\n")) {
    if (line.trim() === "") continue;
    let value;
    try {
      value = JSON.parse(line);
    } catch {
      throw new Error(`buf output is not JSON lines: ${line.slice(0, 200)}`);
    }
    if (!value.path || !value.type || !value.message) {
      throw new Error(`buf finding without path, type or message: ${line.slice(0, 200)}`);
    }
    // buf names the file from its working directory: the repository root in CI
    // (libs/proto/elitea/...), the module root elsewhere (elitea/...).
    findings.push({ ...value, path: value.path.replace(/^(?:\.\/)?libs\/proto\//, "") });
  }
  return findings;
}

function stripCommentsAndStrings(source) {
  return source
    .replace(/\/\*[\s\S]*?\*\//g, " ")
    .replace(/\/\/[^\n]*/g, " ")
    .replace(/"(?:[^"\\\n]|\\.)*"/g, '""');
}

// reservedNumbers returns the set of reserved field numbers (ranges as
// [from, to]) of the first message called name in a proto source, or null when
// the message is not there.
export function reservedNumbers(source, name) {
  const text = stripCommentsAndStrings(source);
  const start = new RegExp(`\\bmessage\\s+${name}\\s*\\{`).exec(text);
  if (!start) return null;
  let depth = 1;
  let i = start.index + start[0].length;
  let own = "";
  while (i < text.length && depth > 0) {
    const c = text[i];
    if (c === "{") depth++;
    else if (c === "}") depth--;
    else if (depth === 1) own += c;
    i++;
  }
  const ranges = [];
  for (const statement of own.matchAll(/\breserved\s+([^;]*);/g)) {
    for (const part of statement[1].split(",")) {
      const range = /^\s*(\d+)(?:\s+to\s+(\d+|max))?\s*$/.exec(part);
      if (!range) continue;
      const from = Number(range[1]);
      const to = range[2] === undefined ? from : range[2] === "max" ? Infinity : Number(range[2]);
      ranges.push([from, to]);
    }
  }
  return ranges;
}

const deletedField = /^Previously present field "(\d+)" with name "[^"]+" on message "([^"]+)" was deleted\.$/;

// evaluate returns { problems, stale }. readProto(path) gives the current file.
export function evaluate(findings, allowed, readProto) {
  const allowedKeys = new Set(allowed.map(key));
  const seen = new Set();
  const problems = [];
  for (const finding of findings) {
    const k = key(finding);
    seen.add(k);
    if (!allowedKeys.has(k)) {
      problems.push(`${finding.path}:${finding.start_line ?? 0}: not allowed: ${finding.message} (${finding.type})`);
      continue;
    }
    if (finding.type !== "FIELD_NO_DELETE") continue;
    const match = deletedField.exec(finding.message);
    if (!match) {
      problems.push(`${finding.path}: cannot read the dropped field out of: ${finding.message}`);
      continue;
    }
    const [, number, message] = match;
    const ranges = reservedNumbers(readProto(finding.path), message);
    if (ranges === null) {
      problems.push(`${finding.path}: message ${message} is not in the file, so field ${number} cannot be checked`);
    } else if (!ranges.some(([from, to]) => Number(number) >= from && Number(number) <= to)) {
      problems.push(`${finding.path}: field number ${number} of ${message} was dropped and is not reserved`);
    }
  }
  const stale = allowed.filter((entry) => !seen.has(key(entry)));
  return { problems, stale };
}

function main(argv) {
  const [findingsFile, protoRoot = "libs/proto"] = argv;
  if (!findingsFile) {
    console.error("usage: check-proto-breaking.mjs <buf json lines file> [libs/proto]");
    return 2;
  }
  const findings = parseFindings(readFileSync(findingsFile, "utf8"));
  const allowed = JSON.parse(readFileSync(join(protoRoot, "breaking-allowed.json"), "utf8")).allowed;
  const { problems, stale } = evaluate(findings, allowed, (path) => readFileSync(join(protoRoot, path), "utf8"));
  if (stale.length > 0) {
    console.log(`${stale.length} allowed finding(s) no longer reported (the change is already on the base); they can be removed.`);
  }
  if (problems.length > 0) {
    console.error(`::error::${problems.length} wire break(s) not covered by libs/proto/breaking-allowed.json:`);
    for (const problem of problems) console.error(`  ${problem}`);
    return 1;
  }
  console.log(`buf breaking: ${findings.length} finding(s), all covered by libs/proto/breaking-allowed.json.`);
  return 0;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) process.exit(main(process.argv.slice(2)));
