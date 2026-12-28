#!/usr/bin/env node
// Print the failed tests of a `go test -json` log with the output they wrote.
//
// editor-lifecycle-postgres.sh runs it when the run fails, so the log of the CI
// job names the failures and their messages (the JSON file is only an artifact).
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

export const MAX_LINES_PER_TEST = 60;

// failureReport returns the lines to print for the text of a `go test -json`
// log: every failed test with its last output lines, then every failed package
// that has no failed test of its own, then lines that are not JSON (a build
// error the go tool wrote to stdout).
export function failureReport(text) {
  const output = new Map();
  const failed = [];
  const loose = [];
  for (const raw of text.split("\n")) {
    if (raw.trim() === "") continue;
    let event;
    try {
      event = JSON.parse(raw);
    } catch {
      loose.push(raw);
      continue;
    }
    const key = `${event.Package ?? ""}\u0000${event.Test ?? ""}`;
    if (event.Action === "output") {
      const lines = output.get(key) ?? [];
      lines.push((event.Output ?? "").replace(/\n$/, ""));
      output.set(key, lines);
    } else if (event.Action === "fail") {
      failed.push([event.Package ?? "", event.Test ?? ""]);
    }
  }
  if (failed.length === 0 && loose.length === 0) {
    return ["editor lifecycle: the log holds no failed test (see the stderr below)"];
  }
  const tail = (lines) => lines.filter((l) => l.trim() !== "").slice(-MAX_LINES_PER_TEST).map((l) => `    ${l}`);
  const report = ["--- failed tests ---"];
  for (const [pkg, test] of failed) {
    if (test === "") continue;
    report.push(`FAIL ${pkg} ${test}`, ...tail(output.get(`${pkg}\u0000${test}`) ?? []));
  }
  for (const [pkg, test] of failed) {
    if (test !== "") continue;
    report.push(`FAIL package ${pkg}`, ...tail(output.get(`${pkg}\u0000`) ?? []));
  }
  report.push(...tail(loose));
  return report;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const path = process.argv[2];
  if (!path) {
    console.error("usage: editor-lifecycle-failures.mjs <go-test-json-log>");
    process.exit(2);
  }
  console.log(failureReport(readFileSync(path, "utf8")).join("\n"));
}
