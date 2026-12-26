#!/usr/bin/env node
// The report of one run (ADR-0055 Amendment 2, Q0.5): statistics over results.jsonl.
//
//   node report.mjs RUN_DIR [REPEAT_DIR...]
//
// Reads RUN_DIR/results.jsonl, run.json and extract-report.json (written by the runner) and writes, next to them,
//   analysis.json       every number of the report;
//   report.md           the report, in plain words;
//   verdict-sample.md   40 verdicts for a person to check, the variant hidden: first the cells whose verdicts
//                       differed between repeats, then a seeded random pick.
// With REPEAT_DIRs, RUN_DIR and the REPEAT_DIRs are repeats of one run (the same questions with other sampling
// seeds): a cell's score is the mean of its repeats and the spread between repeats is reported.
// The bootstrap seed and the number of resamples are fixed below, so the same rows give the same numbers.
//
// Standard library only.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  passMarks, comparisons, recallTable, searchTime, costTable, GROUPS, VARIANTS, variantsIn, strictPoints, points, rng,
  mergeRepeats, chunkRecallTable, judgeableTable, chunkDiagnosis, spread, againstAgent, agentActivity,
} from "./stats.mjs";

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

const judgedVerdicts = ["correct", "partly", "wrong"];

/**
 * The verdicts a person checks: first the cells whose verdicts were not the same in every repeat (one
 * answer of each, in a seeded order), then a seeded random pick of the rest, up to `size`.
 * Without repeats it is the random pick alone. The variant is not shown to the person.
 */
export function verdictSample(rows, size = SAMPLE_SIZE, seed = SAMPLE_SEED) {
  const next = rng(seed);
  const take = (pool, n) => {
    const left = [...pool];
    const out = [];
    while (out.length < n && left.length > 0) out.push(left.splice(Math.floor(next() * left.length), 1)[0]);
    return out;
  };
  const cells = rows.filter((r) => Array.isArray(r.rowsByRepeat));
  const single = (r) => (Array.isArray(r.rowsByRepeat) ? r.rowsByRepeat[0] : r);
  const judgedRow = (r) => judgedVerdicts.includes(r.verdict) && r.answer !== "";
  const disagreeing = cells
    .filter((c) => new Set(c.repeats).size > 1)
    .map((c) => ({ ...(c.rowsByRepeat.find(judgedRow) ?? c.rowsByRepeat[0]), disagreement: c.repeats.join("/") }))
    .filter(judgedRow);
  const first = take(disagreeing, size);
  const used = new Set(first.map((r) => `${r.id}|${r.variant}`));
  const rest = rows
    .map(single)
    .filter(judgedRow)
    .filter((r) => !used.has(`${r.id}|${r.variant}`));
  return [...first, ...take(rest, size - first.length)];
}

export function sampleMarkdown(picked, questionsById) {
  const lines = [
    "# Verdicts to check",
    "",
    `${picked.length} verdicts of the judge (seed ${SAMPLE_SEED}). The judge is the same model that wrote the answers; no second model could be reached, so these are the check. ${picked.some((r) => r.disagreement) ? "The first ones are cells where the verdicts of the repeats differed (the key says which); the rest are a random pick." : "They are a random pick."} The variant that gave each answer is not shown.`,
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
  lines.push("## Key", "", "| # | question | variant | verdicts of the repeats, when they differed |", "| --- | --- | --- | --- |");
  picked.forEach((r, i) => lines.push(`| ${i + 1} | ${r.id} | ${r.variant} | ${r.disagreement ?? ""} |`));
  lines.push("");
  return lines.join("\n");
}

function groupLines(analysis) {
  const vs = analysis.variants;
  const out = [`| group | questions | ${vs.join(" | ")} |`, `| --- | ---: | ${vs.map(() => "---:").join(" | ")} |`];
  for (const c of analysis.comparisons) {
    out.push(`| ${c.group} | ${c.questions} | ${vs.map((v) => f1(c.means[v])).join(" | ")} |`);
  }
  return out;
}

function tableOf(analysis, table, title, digits = f1) {
  const vs = analysis.variants;
  const out = [`${title}:`, "", `| group | ${vs.join(" | ")} |`, `| --- | ${vs.map(() => "---:").join(" | ")} |`];
  for (const r of table) out.push(`| ${r.group} | ${vs.map((v) => digits(r.recall[v])).join(" | ")} |`);
  out.push("");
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

export function analyse(rows, { extraction = null, run = null, repeats = null } = {}) {
  const options = BOOTSTRAP;
  const analysis = {
    bootstrap: options,
    variants: variantsIn(rows),
    repeats: repeats ? repeats.length : 1,
    rows: rows.length,
    questions: new Set(rows.map((r) => r.id)).size,
    pass_marks: passMarks(rows, { ...options, read: points }),
    pass_marks_strict: passMarks(rows, { ...options, read: strictPoints }),
    comparisons: comparisons(rows, { ...options, read: points }),
    comparisons_strict: comparisons(rows, { ...options, read: strictPoints }),
    recall_context: recallTable(rows, "recall_context"),
    recall_returned: recallTable(rows, "recall_returned"),
    chunk_recall_context: chunkRecallTable(rows, "chunk_recall_context"),
    chunk_recall_returned: chunkRecallTable(rows, "chunk_recall_returned"),
    judgeable: judgeableTable(rows),
    simple_diagnosis: chunkDiagnosis(rows),
    multi_diagnosis: chunkDiagnosis(rows, GROUPS[0][1]),
    against_agent: againstAgent(rows, { ...options, read: points }),
    agent: agentActivity(rows),
    spread: repeats && repeats.length > 1 ? spread(repeats, points, { seed: options.seed, resamples: 2000 }) : null,
    search_time_ms: searchTime(rows),
    cost_per_question: costTable(rows),
    verdicts: Object.fromEntries(
      variantsIn(rows).map((v) => {
        const mine = rows.filter((r) => r.variant === v);
        const count = (w) => mine.reduce((n, r) => n + (Array.isArray(r.repeats) ? r.repeats : [r.verdict]).filter((x) => x === w).length, 0);
        return [v, { correct: count("correct"), partly: count("partly"), wrong: count("wrong"), judge_failed: count("judge_failed"), not_judged: count("not_judged") }];
      }),
    ),
    empty_answers: rows.filter((r) => r.answer === "").length,
    extraction,
    run,
  };
  return analysis;
}

const pct1 = (x) => (Number.isFinite(x) ? `${x.toFixed(0)}` : "n/a");

function spreadLines(analysis) {
  const sp = analysis.spread;
  if (!sp) return [];
  const vs = analysis.variants;
  const L = ["## Noise: the repeats", ""];
  L.push(`The run was repeated ${sp.repeats} times with other sampling seeds (temperature and seed of the answers, the verdicts and the turns of F; the same chunks for A to E). The score of a cell below is the mean of its repeats. Mean points of each repeat, then the lowest, the highest and the standard deviation between repeats:`, "");
  L.push(`| group | variant | ${Array.from({ length: sp.repeats }, (_, i) => `repeat ${i + 1}`).join(" | ")} | lowest | highest | sd |`, `| --- | --- | ${Array.from({ length: sp.repeats }, () => "---:").join(" | ")} | ---: | ---: | ---: |`);
  for (const g of sp.groups) {
    if (!["multi", "simple"].includes(g.group)) continue;
    for (const v of vs) {
      const x = g.variants[v];
      L.push(`| ${g.group} | ${v} | ${x.repeats.map(f1).join(" | ")} | ${f1(x.lowest)} | ${f1(x.highest)} | ${f1(x.sd)} |`);
    }
  }
  L.push("", "Share of cells (a question and a variant) whose verdict was not the same in every repeat:", "", `| variant | ${vs.join(" | ")} |`, `| --- | ${vs.map(() => "---:").join(" | ")} |`);
  L.push(`| cells that differed, percent | ${vs.map((v) => pct1(sp.verdict_flips[v].share)).join(" | ")} |`, "");
  L.push(`The pass marks, repeat by repeat: ${sp.pass_marks_per_repeat.map((m, i) => `repeat ${i + 1}: multi-document mark ${verdictWord(m.multi)}, simple mark C ${verdictWord(m.simple.C)} / D ${verdictWord(m.simple.D)}`).join("; ")}.`, "");
  return L;
}

function chunkLines(analysis) {
  const L = ["## Retrieval recall at the level of the chunk (percent)", ""];
  L.push("A supporting quote of the question set is looked for in the chunks: a chunk holds it when the quote's words stand in it in order, or nine in ten of its distinct words do. Only quotes that some chunk of their own document holds can be judged this way (a quote cut across a chunk border or edited more than that cannot). Recall at this level is the share of those quotes a chunk of the answer prompt holds; beside it, the share a returned chunk holds even if the token budget left it out of the prompt.", "");
  L.push("| group | questions | supports | supports that can be judged | questions with one |", "| --- | ---: | ---: | ---: | ---: |");
  for (const j of analysis.judgeable) L.push(`| ${j.group} | ${j.questions} | ${j.supports} | ${j.judgeable_supports} | ${j.questions_with_a_judgeable_support} |`);
  L.push("");
  L.push(...tableOf(analysis, analysis.chunk_recall_context, "Chunk recall, in the prompt"));
  L.push(...tableOf(analysis, analysis.chunk_recall_returned, "Chunk recall, returned by the search"));
  for (const [title, table] of [["Simple questions", analysis.simple_diagnosis], ["Multi-document questions", analysis.multi_diagnosis]]) {
    L.push(`${title}, where the supporting chunk was (cells that can be judged):`, "");
    L.push("| variant | cells | chunk in the prompt | returned but cut by the budget | not returned | median rank of the chunk | median chunks in the prompt | median chunks returned | points when the chunk was in the prompt | points when it was not |", "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |");
    for (const v of analysis.variants) {
      const d = table[v];
      L.push(`| ${v} | ${d.cells} | ${d.in_prompt} | ${d.returned_but_cut} | ${d.not_returned} | ${f1(d.median_support_rank)} | ${f1(d.median_chunks_in_prompt)} | ${f1(d.median_chunks_returned)} | ${f1(d.points_when_in_prompt)} | ${f1(d.points_when_not_in_prompt)} |`);
    }
    L.push("");
  }
  return L;
}

function agentLines(analysis) {
  const a = analysis.against_agent;
  if (!a) return [];
  const L = ["## F, the model that searches by itself", ""];
  L.push("F is today's search given to the model as a tool: it may search up to five times, and everything it reads shares the same token budget as the passages of the other variants. It is extra information and not a pass mark. Whether the best variant also beats F (a mean difference above zero and a 95% interval above zero):", "");
  L.push("| group | best of A to E | against F, points [95% interval] | beats F | best of C, D, E | against F, points [95% interval] | beats F |", "| --- | --- | --- | --- | --- | --- | --- |");
  for (const [group, x] of Object.entries(a)) {
    L.push(`| ${group} (${x.questions} questions) | ${x.best_of_a_to_e.variant} | ${interval(x.best_of_a_to_e)} | ${x.best_of_a_to_e.beats ? "yes" : "no"} | ${x.best_of_graph.variant} | ${interval(x.best_of_graph)} | ${x.best_of_graph.beats ? "yes" : "no"} |`);
  }
  const g = analysis.agent;
  L.push("", `F made ${f2(g.mean_searches)} searches per question on average; ${g.no_search} of ${g.answers} answers came without any search and ${g.used_all_searches} used all of them; ${f2(g.mean_calls)} model calls per question for the turns and the verdict.`, "");
  return L;
}

export function reportMarkdown(analysis) {
  const pm = analysis.pass_marks;
  const ps = analysis.pass_marks_strict;
  const run = analysis.run ?? {};
  const ex = analysis.extraction;
  const vs = analysis.variants;
  const L = [];
  L.push("# Graph search test: quality run", "");
  L.push(`Run: ${run.name ?? "?"}. Split: ${run.split ?? "?"}. Settings: sha256 ${run.settings_sha256 ?? "?"}${run.frozen ? " (frozen)" : " (not frozen)"}. Code revision: ${run.revision || "not recorded"}.`);
  L.push(`${analysis.questions} questions, ${analysis.rows} rows (${vs.length} variants each${analysis.repeats > 1 ? `, ${analysis.repeats} repeats merged into one cell per question and variant` : ""}). Questions left out for a missing supporting document: ${(run.summary?.left_out ?? []).length}.`, "");
  L.push("A correct answer is 1 point, a partly correct one 0.5, a wrong one 0. Means are in percent. The strict reading, in which only a correct answer counts, is below each table where it differs in outcome.", "");
  L.push("## Pass marks", "");
  L.push("The pass marks are those of ADR-0055 Amendment 2 and cover the variants A to D. E and F are extra information.", "");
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
  L.push(...agentLines(analysis));
  L.push(...spreadLines(analysis));
  L.push("## Paired differences", "", "Each difference is the mean over the questions of the group of (left variant minus right variant), in points of 100, with the 95% percentile interval of a paired bootstrap over the questions " + `(seed ${analysis.bootstrap.seed}, ${analysis.bootstrap.resamples} resamples). A question without a verdict for some variant is left out of every comparison of its group.`, "", ...differenceLines(analysis), "");
  L.push("## Retrieval recall of the supporting documents (percent)", "");
  L.push("Recall is the share of a question's supporting documents among the chunks the answer prompt held (all variants get the same token budget); the second table counts all chunks the search returned. A document in the prompt does not mean its supporting passage is: see the recall of the chunk below.", "");
  L.push(...tableOf(analysis, analysis.recall_context, "In the prompt"));
  L.push(...tableOf(analysis, analysis.recall_returned, "Returned by the search"));
  L.push(...chunkLines(analysis));
  L.push("## Search time (milliseconds, no model call inside)", "", "| variant | n | p50 | p95 | mean |", "| --- | ---: | ---: | ---: | ---: |");
  for (const v of vs) {
    const t = analysis.search_time_ms[v];
    L.push(`| ${v} | ${t.n} | ${f2(t.p50)} | ${f2(t.p95)} | ${f2(t.mean)} |`);
  }
  L.push("", "F makes its searches between model turns; its time is not a search time and is not shown.", "");
  L.push("## Model calls and tokens per question", "", "| variant | calls | prompt tokens | tokens written | of which reasoning | model seconds |", "| --- | ---: | ---: | ---: | ---: | ---: |");
  for (const v of vs) {
    const c = analysis.cost_per_question[v];
    L.push(`| ${v} | ${f2(c.calls)} | ${Math.round(c.prompt_tokens)} | ${Math.round(c.completion_tokens)} | ${Math.round(c.reasoning_tokens)} | ${f1(c.seconds)} |`);
  }
  L.push("", "Calls are the answer, the verdict and, for B, the split of the question (with any repeat of an unreadable JSON answer); for F every turn of the model is a call, and each turn carries the passages read so far.", "");
  if (ex) {
    L.push("## Extraction", "", `${ex.chunks} chunks read with ${ex.model} at reasoning effort ${ex.effort} (prompt version ${ex.prompt_version}).`, "");
    L.push(`- ${ex.model_calls} model calls (${ex.retry_calls} repeats), ${ex.prompt_tokens} prompt tokens, ${ex.completion_tokens} tokens written (${ex.reasoning_tokens} of reasoning), ${f1(ex.model_seconds / 3600)} hours of model time.`);
    L.push(`- ${ex.failed_chunks} chunks gave nothing (${ex.transient_failures} may be read again); ${ex.chunks_without_entities} gave no entity; ${ex.answers_repaired_or_unreadable} answers were not valid JSON as written; ${ex.empty_answers} answers had no text; ${ex.schema_echoes ?? 0} answers held their content inside a copy of the schema and were read from inside it; ${ex.retried_answers ?? 0} first answers held no records and were asked again once, ${ex.repaired_answers ?? 0} of them repaired by the second answer.`);
    L.push(`- ${ex.entities} entity records, ${ex.relations} relation records and ${ex.claims} claims before entity resolution.`, "");
  }
  L.push("## Judge", "", "The judge is the same model as the one that wrote the answers: no second model could be reached. It is given the question, the reference answer, the needed facts and one answer, never the variant, and the verdicts were made in a seeded random order. A person should check the sample in verdict-sample.md before the verdicts are relied on; the sample starts with the cells whose verdicts changed between repeats, where the judge or the answer was least stable.", "");
  L.push(`| variant | correct | partly | wrong | judge failed |`, "| --- | ---: | ---: | ---: | ---: |");
  for (const v of vs) {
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
  if (!dir) throw new Error("usage: report.mjs RUN_DIR [REPEAT_DIR...]");
  const dirs = argv.length > 1 ? argv.slice(1) : [dir];
  if (argv.length > 1 && !dirs.includes(dir)) dirs.unshift(dir);
  const runs = dirs.map((d) => readJsonl(path.join(d, "results.jsonl")));
  const rows = mergeRepeats(runs);
  const read = (name) => (fs.existsSync(path.join(dir, name)) ? JSON.parse(fs.readFileSync(path.join(dir, name), "utf8")) : null);
  const run = read("run.json");
  const extraction = read("extract-report.json");
  const analysis = analyse(rows, { extraction, run, repeats: runs.length > 1 ? runs : null });
  const here = path.dirname(fileURLToPath(import.meta.url));
  const questions = readJsonl(path.join(here, "..", "questions.jsonl"));
  const byId = new Map(questions.map((q) => [q.id, q]));
  fs.writeFileSync(path.join(dir, "analysis.json"), JSON.stringify(analysis, null, 2) + "\n");
  fs.writeFileSync(path.join(dir, "report.md"), reportMarkdown(analysis));
  fs.writeFileSync(path.join(dir, "verdict-sample.md"), sampleMarkdown(verdictSample(rows), byId));
  console.log(`report: ${path.join(dir, "report.md")}`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main(process.argv.slice(2));
