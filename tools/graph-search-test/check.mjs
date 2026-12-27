#!/usr/bin/env node
// The graph search test's question set is well formed (ADR-0055 Amendment 2,
// phase Q0.1, issue 4710).
//
// It refuses, with every problem listed:
//
//   * a question with no reference answer, or no question text;
//   * a supporting document that is not in the corpus manifest or does not
//     exist at the manifest's revision, or whose blob differs from the manifest;
//   * a quote that is not in its document, or not under the named section;
//   * a multi question with fewer than two different documents, or a simple
//     one without exactly one;
//   * a duplicate id or a duplicate question;
//   * a split that is not the rule of splitFor(id) (lib.mjs);
//   * fewer than 200 questions of either kind, or a benchmark share of the
//     multi questions that is not the minority.
//
// The documents are read with git at the manifest's revision, never from the
// working tree. In a shallow clone the revision is missing: pass --fetch.
//
//   node tools/graph-search-test/check.mjs [--fetch] [--draft FILE] [--write-splits]
//
// --draft FILE checks a file in progress: no ids, splits or counts.
// --write-splits rewrites the split of every question of questions.jsonl by the rule.
//
// Standard library only, so the job installs nothing for it.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { gitReader, readJsonl, splitFor, validate, validateManifest } from "./lib.mjs";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPOSITORY_ROOT = path.resolve(HERE, "..", "..");

export function run(argv, { here = HERE, root = REPOSITORY_ROOT, log = console.log, readerFactory = gitReader, min } = {}) {
  const args = { fetch: false, draft: null, writeSplits: false };
  for (let i = 0; i < argv.length; i += 1) {
    if (argv[i] === "--fetch") args.fetch = true;
    else if (argv[i] === "--write-splits") args.writeSplits = true;
    else if (argv[i] === "--draft") args.draft = argv[(i += 1)];
    else throw new Error(`unknown argument ${argv[i]}`);
  }
  const manifest = JSON.parse(fs.readFileSync(path.join(here, "corpus.json"), "utf8"));
  const reader = readerFactory(manifest.revision, root);
  if (!reader.has()) {
    if (!args.fetch) return [`revision ${manifest.revision} is not in this clone; run with --fetch`];
    reader.fetch();
  }
  const samplePath = path.join(here, manifest.benchmark?.file ?? "benchmark/none.jsonl");
  const passageRows = fs.existsSync(samplePath) ? readJsonl(samplePath) : [];
  const errors = args.draft === null ? validateManifest({ manifest, reader, passageRows }) : [];
  const passages = new Map(passageRows.filter((r) => r.value?.id).map((r) => [r.value.id, r.value]));

  const file = args.draft ?? path.join(here, "questions.jsonl");
  const rows = readJsonl(file);
  if (args.writeSplits) {
    const text = rows.map(({ value }) => JSON.stringify({ ...value, split: splitFor(value.id) })).join("\n") + "\n";
    fs.writeFileSync(file, text);
    log(`split rewritten for ${rows.length} questions`);
    return [];
  }
  const result = validate({ rows, manifest, reader, passages, options: { draft: args.draft !== null, min } });
  errors.push(...result.errors);
  log(JSON.stringify(result.stats));
  return errors;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const errors = run(process.argv.slice(2));
  if (errors.length > 0) {
    for (const e of errors.slice(0, 200)) console.error(`::error::${e}`);
    console.error(`${errors.length} problem(s)`);
    process.exit(1);
  }
  console.log("graph-search-test question set: ok");
}
