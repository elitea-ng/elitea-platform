#!/usr/bin/env node
// Writes review-sample.md: a seeded random sample of the questions for a person
// to review (20 multi, 10 simple). Same seed and same questions give the same file.
//
//   node tools/graph-search-test/sample.mjs

import { createHash } from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { readJsonl } from "./lib.mjs";

const HERE = path.dirname(fileURLToPath(import.meta.url));
export const SEED = "graph-search-test-review-1";
export const SAMPLE = { multi: 20, simple: 10 };

const rank = (id) => createHash("sha256").update(`${SEED}:${id}`).digest("hex");

export function pick(questions) {
  const out = [];
  for (const [kind, n] of Object.entries(SAMPLE)) {
    out.push(...questions.filter((q) => q.kind === kind).sort((a, b) => (rank(a.id) < rank(b.id) ? -1 : 1)).slice(0, n));
  }
  return out;
}

export function render(sample) {
  const lines = [
    "# Review sample",
    "",
    `A seeded random sample (seed \`${SEED}\`) of ${sample.length} questions: ${SAMPLE.multi} multi, ${SAMPLE.simple} simple.`,
    "For each: is the answer right, does it follow from the quotes, and (multi) does it really need every listed document?",
    "Write the verdict after `Verdict:` (ok, or the problem). A question that fails is fixed or removed in `questions.jsonl` (the check keeps the minimums).",
    "",
  ];
  for (const q of sample) {
    lines.push(`## ${q.id} (${q.kind}, ${q.form}, ${q.source}, ${q.split})`, "", `**Question:** ${q.question}`, "", `**Reference answer:** ${q.answer}`, "");
    q.supporting.forEach((s, i) => {
      lines.push(`- \`${s.doc}\`, section "${s.section}"${q.needs?.[i] ? `: ${q.needs[i]}` : ""}`);
      lines.push(`  > ${s.quote.replace(/\s+/g, " ")}`);
    });
    lines.push("", "Verdict: ", "");
  }
  return `${lines.join("\n")}\n`;
}

if (process.argv[1] && fileURLToPath(import.meta.url) === path.resolve(process.argv[1])) {
  const questions = readJsonl(path.join(HERE, "questions.jsonl")).map((r) => r.value);
  const sample = pick(questions);
  fs.writeFileSync(path.join(HERE, "review-sample.md"), render(sample));
  console.log(`${sample.length} questions written to review-sample.md`);
}
