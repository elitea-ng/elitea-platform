#!/usr/bin/env node
// The report of one run (ADR-0055 Amendment 2, Q0.5): statistics over results.jsonl.
//
//   node report.mjs RUN_DIR [OUT_DIR]
//
// Reads RUN_DIR/results.jsonl, run.json and extract-report.json (written by the runner) and writes, next to them,
//   analysis.json       every number of the report;
//   report.md           the report, in plain words;
//   verdict-sample.md   a seeded random sample of 40 verdicts for a person to check, the variant hidden.
// The bootstrap seed and the number of resamples are fixed below, so the same rows give the same numbers.
//
// Standard library only.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { passMarks, comparisons, recallTable, searchTime, costTable, variantMeans, pairedSet, GROUPS, VARIANTS, strictPoints, points, mean, rng } from "./stats.mjs";

export const BOOTSTRAP = { seed: 20261225, resamples: 10000 };
export const SAMPLE_SIZE = 40;
export const SAMPLE_SEED = 20261226;

export function readJsonl(file) {
  return fs.readFileSync(file, "utf8").split("\n").filter((l) => l.trim() !== "").map((l) => JSON.parse(l));
}

const f1 = (x) => (Number.isFinite(x) ? x.toFixed(1) : "n/a");
const f2 = (x) => (Number.isFinite(x) ? x.toFixed(2) : "n/a");
const sign = (x) => (Number.isFinite(x) ? (x >= 0 ? "+" : "") + x.toFixed(1) : "n/a");
const interval = (d) => `${sign(d.mean)} [${sign(d.lo)}, ${sign(d.hi)}]`;
const verdictWord = (pass) => (pass ? "met" : "not met");

/** A seeded sample (without replacement) of the judged rows, the variant hidden. */
export function verdictSample(rows, size = SAMPLE_SIZE, seed = SAMPLE_SEED) {
  const judged = rows.filter((r) => ["correct", "partly", "wrong"].includes(r.verdict) && r.answer !== "");
  const next = rng(seed);
  const pool = [...judged];
  const picked = [];
  while (picked.length < size && pool.length > 0) {
    picked.push(pool.splice(Math.floor(next() * pool.length), 1)[0]);
  }
  return picked;
}

export function sampleMarkdown(picked, questionsById) {
  const lines = [
    "# Verdicts to check",
    "",
    `${picked.length} verdicts of the judge, picked at random (seed ${SAMPLE_SEED}). The variant that gave each answer is not shown.`,
    "For each one, write whether you agree with the judge: agree / disagree, and a word why. The key to the variants is at the end.",
    "",
  ];
  picked.forEach((r, i) => {
    const q = questionsById.get(r.id);
    lines.push(`## ${i + 1}. ${r.id}`, "");
    lines.push(`Question: ${q ? q.question : "(question text not available)"}`, "");
    lines.push(`Reference answer: ${q ? q.answer : ""}`, "");
    lines.push("Answer:", "", ...r.answer.split("\n").map((l) => `> ${l}`), "");
    lines.push(`Judge: **${r.verdict}**. ${r.reason}`, "");
    lines.push("Your check: agree / disagree: ", "");
  });
  lines.push("## Key", "", "| # | question | variant |", "| --- | --- | --- |");
  picked.forEach((r, i) => lines.push(`| ${i + 1} | ${r.id} | ${r.variant} |`));
  lines.push("");
  return lines.join("\n");
}

function groupLines(analysis) {
  const out = ["| group | questions | A | B | C | D |", "| --- | ---: | ---: | ---: | ---: | ---: |"];
  for (const c of analysis.comparisons) {
    out.push(`| ${c.group} | ${c.questions} | ${VARIANTS.map((v) => f1(c.means[v])).join(" | ")} |`);
  }
  return out;
}

function differenceLines(analysis) {
  const out = ["| group | pair | difference, points [95% interval of the paired difference] |", "| --- | --- | --- |"];
  for (const c of analysis.comparisons) {
    for (const [pair, d] of Object.entries(c.differences)) {
      out.push(`| ${c.group} | ${pair.replace("-", " minus ")} | ${interval(d)} |`);
    }
  }
  return out;
}

export function analyse(rows, { extraction = null, run = null } = {}) {
  const options = BOOTSTRAP;
  const analysis = {
    bootstrap: options,
    rows: rows.length,
    questions: new Set(rows.map((r) => r.id)).size,
    pass_marks: passMarks(rows, { ...options, read: points }),
    pass_marks_strict: passMarks(rows, { ...options, read: strictPoints }),
    comparisons: comparisons(rows, { ...options, read: points }),
    comparisons_strict: comparisons(rows, { ...options, read: strictPoints }),
    recall_context: recallTable(rows, "recall_context"),
    recall_returned: recallTable(rows, "recall_returned"),
    search_time_ms: searchTime(rows),
    cost_per_question: costTable(rows),
    verdicts: Object.fromEntries(
      VARIANTS.map((v) => {
        const mine = rows.filter((r) => r.variant === v);
        const count = (w) => mine.filter((r) => r.verdict === w).length;
        return [v, { correct: count("correct"), partly: count("partly"), wrong: count("wrong"), judge_failed: count("judge_failed"), not_judged: count("not_judged") }];
      }),
    ),
    empty_answers: rows.filter((r) => r.answer === "").length,
    extraction,
    run,
  };
  return analysis;
}

export function reportMarkdown(analysis) {
  const pm = analysis.pass_marks;
  const ps = analysis.pass_marks_strict;
  const run = analysis.run ?? {};
  const ex = analysis.extraction;
  const L = [];
  L.push("# Graph search test: quality run", "");
  L.push(`Run: ${run.name ?? "?"}. Split: ${run.split ?? "?"}. Settings: sha256 ${run.settings_sha256 ?? "?"}${run.frozen ? " (frozen)" : " (not frozen)"}. Code revision: ${run.revision || "not recorded"}.`);
  L.push(`${analysis.questions} questions, ${analysis.rows} rows (four variants each). Questions left out for a missing supporting document: ${(run.summary?.left_out ?? []).length}.`, "");
  L.push("A correct answer is 1 point, a partly correct one 0.5, a wrong one 0. Means are in percent. The strict reading, in which only a correct answer counts, is below each table where it differs in outcome.", "");
  L.push("## Pass marks", "");
  L.push("| mark | measured | result |", "| --- | --- | --- |");
  L.push(`| Multi-document questions: C or D at least 10 points above the better of A and B, interval above zero | better of A and B is ${pm.multi.better_of_a_and_b} (${f1(pm.multi.means[pm.multi.better_of_a_and_b])}); C ${interval(pm.multi.against.C)}; D ${interval(pm.multi.against.D)} (${pm.multi.questions} questions) | ${verdictWord(pm.multi.pass)} |`);
  L.push(`| Simple questions: at most 2 points worse than A | C ${interval(pm.simple.against_a.C)}; D ${interval(pm.simple.against_a.D)} (${pm.simple.questions} questions) | C ${verdictWord(pm.simple.pass.C)}, D ${verdictWord(pm.simple.pass.D)} |`);
  L.push(`| Search time, p95, 8 clients, 1 million relations | not measured by this run: the workflow graph-search-latency.yml measures it on a synthetic graph. Search times of this run, on a small real index, are below. | see that workflow |`);
  L.push(`| Visibility | not measured by this run: the integration tests of the layout check it. | see those tests |`);
  if (ex) {
    L.push(`| Cost of extraction per 1,000 chunks | ${f1(ex.per_1000_chunks.model_calls)} calls, ${Math.round(ex.per_1000_chunks.prompt_tokens)} prompt tokens, ${Math.round(ex.per_1000_chunks.completion_tokens)} tokens written, ${f1(ex.per_1000_chunks.model_hours_serial)} hours of model time one request at a time | reported, for the owner to judge |`);
  }
  L.push("");
  L.push(`Strict reading (only correct counts): multi, C ${interval(ps.multi.against.C)}, D ${interval(ps.multi.against.D)} against the better of A and B (${ps.multi.better_of_a_and_b}); simple, C ${interval(ps.simple.against_a.C)}, D ${interval(ps.simple.against_a.D)} against A. Multi-document mark ${verdictWord(ps.multi.pass)}; simple mark C ${verdictWord(ps.simple.pass.C)}, D ${verdictWord(ps.simple.pass.D)}.`, "");
  L.push("## Correct answers by group (mean points, percent)", "", ...groupLines(analysis), "");
  L.push("## Paired differences", "", "Each difference is the mean over the questions of the group of (left variant minus right variant), in points of 100, with the 95% percentile interval of a paired bootstrap over the questions " + `(seed ${analysis.bootstrap.seed}, ${analysis.bootstrap.resamples} resamples). A question without a verdict for some variant is left out of every comparison of its group.`, "", ...differenceLines(analysis), "");
  L.push("## Retrieval recall of the supporting documents (percent)", "");
  L.push("Recall is the share of a question's supporting documents among the chunks the answer prompt held (all variants get the same token budget); the second table counts all chunks the search returned.", "");
  for (const [title, table] of [["In the prompt", analysis.recall_context], ["Returned by the search", analysis.recall_returned]]) {
    L.push(`${title}:`, "", "| group | A | B | C | D |", "| --- | ---: | ---: | ---: | ---: |");
    for (const r of table) L.push(`| ${r.group} | ${VARIANTS.map((v) => f1(r.recall[v])).join(" | ")} |`);
    L.push("");
  }
  L.push("## Search time (milliseconds, no model call inside)", "", "| variant | n | p50 | p95 | mean |", "| --- | ---: | ---: | ---: | ---: |");
  for (const v of VARIANTS) {
    const t = analysis.search_time_ms[v];
    L.push(`| ${v} | ${t.n} | ${f2(t.p50)} | ${f2(t.p95)} | ${f2(t.mean)} |`);
  }
  L.push("", "## Model calls and tokens per question", "", "| variant | calls | prompt tokens | tokens written | of which reasoning | model seconds |", "| --- | ---: | ---: | ---: | ---: | ---: |");
  for (const v of VARIANTS) {
    const c = analysis.cost_per_question[v];
    L.push(`| ${v} | ${f2(c.calls)} | ${Math.round(c.prompt_tokens)} | ${Math.round(c.completion_tokens)} | ${Math.round(c.reasoning_tokens)} | ${f1(c.seconds)} |`);
  }
  L.push("", "Calls are the answer, the verdict and, for B, the split of the question (with any repeat of an unreadable JSON answer).", "");
  if (ex) {
    L.push("## Extraction", "", `${ex.chunks} chunks read with ${ex.model} at reasoning effort ${ex.effort} (prompt version ${ex.prompt_version}).`, "");
    L.push(`- ${ex.model_calls} model calls (${ex.retry_calls} repeats), ${ex.prompt_tokens} prompt tokens, ${ex.completion_tokens} tokens written (${ex.reasoning_tokens} of reasoning), ${f1(ex.model_seconds / 3600)} hours of model time.`);
    L.push(`- ${ex.failed_chunks} chunks gave nothing (${ex.transient_failures} may be read again); ${ex.chunks_without_entities} gave no entity; ${ex.answers_repaired_or_unreadable} answers were not valid JSON as written; ${ex.empty_answers} answers had no text.`);
    L.push(`- ${ex.entities} entity records, ${ex.relations} relation records and ${ex.claims} claims before entity resolution.`, "");
  }
  L.push("## Judge", "", "The judge is the same model as the one that wrote the answers. It is given the question, the reference answer, the needed facts and one answer, never the variant, and the verdicts were made in a seeded random order. A person should check the sample in verdict-sample.md before the verdicts are relied on.", "");
  L.push("| variant | correct | partly | wrong | judge failed |", "| --- | ---: | ---: | ---: | ---: |");
  for (const v of VARIANTS) {
    const x = analysis.verdicts[v];
    L.push(`| ${v} | ${x.correct} | ${x.partly} | ${x.wrong} | ${x.judge_failed} |`);
  }
  L.push("", `Answers without text (counted wrong, no verdict asked): ${analysis.empty_answers}.`, "");
  L.push("## Limits", "");
  L.push("- One model wrote the questions, the answers and the verdicts' judgement; a model judging its own answers can favour its own style. The sample for a person is the check.");
  L.push("- The questions and their reference answers were drafted by models and checked by models; a person has reviewed a sample only.");
  L.push("- Context budgets are counted in cl100k tokens; the chat model has its own tokenizer.");
  L.push("- The platform documents are one repository's documentation; the benchmark is Wikipedia trivia with bridge questions only.");
  L.push("");
  return L.join("\n");
}

function main(argv) {
  const dir = argv[0];
  if (!dir) throw new Error("usage: report.mjs RUN_DIR [QUESTIONS_DIR]");
  const rows = readJsonl(path.join(dir, "results.jsonl"));
  const read = (name) => (fs.existsSync(path.join(dir, name)) ? JSON.parse(fs.readFileSync(path.join(dir, name), "utf8")) : null);
  const run = read("run.json");
  const extraction = read("extract-report.json");
  const analysis = analyse(rows, { extraction, run });
  const here = path.dirname(fileURLToPath(import.meta.url));
  const questions = readJsonl(path.join(here, "..", "questions.jsonl"));
  const byId = new Map(questions.map((q) => [q.id, q]));
  fs.writeFileSync(path.join(dir, "analysis.json"), JSON.stringify(analysis, null, 2) + "\n");
  fs.writeFileSync(path.join(dir, "report.md"), reportMarkdown(analysis));
  fs.writeFileSync(path.join(dir, "verdict-sample.md"), sampleMarkdown(verdictSample(rows), byId));
  console.log(`report: ${path.join(dir, "report.md")}`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main(process.argv.slice(2));
