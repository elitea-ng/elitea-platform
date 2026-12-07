// Every registered security signal producer path starts the no-content
// journey (ADR-0058 E0.12, issue 2339).
//
// The journey (services/elitea-main/internal/securitysignal/
// nocontent_journey_postgres_integration_test.go) runs in the Go shard job.
// Producers outside services/elitea-main (the gateway, the worker, the egress
// proxy) live in paths that job's filter does not cover by default, so a
// change to one of them would not run the proof. Each producer story lists
// its paths in scripts/ci/signal-producer-paths.json; this guard fails when a
// listed path is not covered by the filter of the journey's job in
// scripts/ci/tier-paths.json.
//
// A listed path may be a glob. It is covered when a representative file of it
// reaches the job's filter: the path itself with each glob segment replaced
// by a plain name, so "a/**" is checked as "a/x.go" and "a/*.go" as "a/x.go".
//
// Usage: node scripts/ci/check-signal-producer-paths.mjs

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { isEntrypoint } from "./py-compat.mjs";
import { reaches, TIERS_FILE } from "./tier-changes.mjs";

const SELF = fileURLToPath(import.meta.url);
export const PRODUCERS_FILE = path.join(path.dirname(SELF), "signal-producer-paths.json");

/** A file the listed path (a glob or a file) stands for. */
export function representative(listed) {
  return listed
    .replace(/\*\*\/?$/, "x.go")
    .replace(/\*\*\//g, "x/")
    .replace(/\*/g, "x");
}

/**
 * The errors of one producers document against one tiers document: an empty
 * list when every path is covered.
 */
export function check(producers, tiers) {
  const errors = [];
  const jobID = producers?.job;
  if (typeof jobID !== "string" || jobID === "") {
    return ["signal-producer-paths.json: no \"job\" (the job that runs the no-content journey)"];
  }
  const job = tiers?.jobs?.[jobID];
  if (!job || !Array.isArray(job.paths) || job.paths.length === 0) {
    return [`signal-producer-paths.json: job ${jobID} has no path list in tier-paths.json`];
  }
  if (!Array.isArray(producers.producers)) {
    return ["signal-producer-paths.json: no \"producers\" list"];
  }
  for (const producer of producers.producers) {
    const name = producer?.name;
    if (typeof name !== "string" || name === "") {
      errors.push("signal-producer-paths.json: a producer has no name");
      continue;
    }
    if (!Array.isArray(producer.paths) || producer.paths.length === 0) {
      errors.push(`${name}: lists no paths`);
      continue;
    }
    for (const listed of producer.paths) {
      if (typeof listed !== "string" || listed === "" || listed.startsWith("!")) {
        errors.push(`${name}: ${JSON.stringify(listed)} is not a repository path`);
        continue;
      }
      if (!reaches([representative(listed)], job.paths)) {
        errors.push(
          `${name}: ${listed} is not covered by the ${jobID} path filter in scripts/ci/tier-paths.json, ` +
            "so a change to it would not run the no-content journey; add it to that job's paths",
        );
      }
    }
  }
  return errors;
}

export function main(log = console.log, readFile = (p) => fs.readFileSync(p, "utf8")) {
  const errors = check(JSON.parse(readFile(PRODUCERS_FILE)), JSON.parse(readFile(TIERS_FILE)));
  for (const e of errors) log(`::error::${e}`);
  if (errors.length === 0) log("signal producer paths: every registered producer path runs the no-content journey");
  return errors.length === 0 ? 0 : 1;
}

if (isEntrypoint(import.meta.url)) {
  process.exitCode = main();
}
