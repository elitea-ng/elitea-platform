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
  mergeRepeats, chunkRecallTable, judgeableTable, chunkDiagnosis, spread, againstAgent, agentActivity, agentMeasured,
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
 * The verdicts a person checks, stratified by the verdict of the judge: about a third each of correct,
 * partly and wrong, so that agreement can be reported per verdict (an overall rate would be dominated by
 * the common verdict, and a sample without "wrong" cannot test the judge). Each question at most once;
 * within a verdict the pick spreads over the variants, the groups (multi, simple) and the corpora as far
 * as it can (the candidate whose variant, group and corpus are least used so far, a seeded random choice
 * among equals); the order is then shuffled. One answer of each cell: a repeat whose verdict is the stratum.
 * The variant is not shown to the person.
 */
export function verdictSample(rows, size = SAMPLE_SIZE, seed = SAMPLE_SEED) {
  const next = rng(seed);
  const judgedRow = (r) => judgedVerdicts.includes(r.verdict) && r.answer !== "";
  const cellRows = (r) => (Array.isArray(r.rowsByRepeat) ? r.rowsByRepeat : [r]);
  const strata = judgedVerdicts.map((verdict, i) => ({
    verdict,
    want: Math.floor(size / 3) + (i < size % 3 ? 1 : 0),
    pool: rows.flatMap((cell) => {
      const mine = cellRows(cell).filter((r) => judgedRow(r) && r.verdict === verdict);
      if (mine.length === 0) return [];
      const r = mine[Math.floor(next() * mine.length)];
      const flips = Array.isArray(cell.repeats) && new Set(cell.repeats).size > 1 ? cell.repeats.join("/") : undefined;
      return [{ ...r, disagreement: flips }];
    }),
  }));
  // The scarcest stratum picks first, so that it is not starved by the questions the others took.
  const order = [...strata].sort((x, y) => x.pool.length - y.pool.length);
  const usedQuestions = new Set();
  const used = { variant: new Map(), kind: new Map(), source: new Map() };
  const count = (m, k) => m.get(k) ?? 0;
  const picked = [];
  for (const st of order) {
    for (let n = 0; n < st.want; n++) {
      const open = st.pool.filter((r) => !usedQuestions.has(r.id));
      if (open.length === 0) break;
      const cost = (r) => count(used.variant, r.variant) * 4 + count(used.kind, r.kind) * 2 + count(used.source, r.source);
      const best = Math.min(...open.map(cost));
      const ties = open.filter((r) => cost(r) === best);
      const r = ties[Math.floor(next() * ties.length)];
      usedQuestions.add(r.id);
      for (const [m, k] of [[used.variant, r.variant], [used.kind, r.kind], [used.source, r.source]]) m.set(k, count(m, k) + 1);
      picked.push(r);
    }
  }
  for (let i = picked.length - 1; i > 0; i--) {
    const j = Math.floor(next() * (i + 1));
    [picked[i], picked[j]] = [picked[j], picked[i]];
  }
  return picked;
}

export function sampleMarkdown(picked, questionsById) {
  const lines = [
    "# Verdicts to check",
    "",
    `${picked.length} verdicts of the judge (seed ${SAMPLE_SEED}). The judge is the same model that wrote the answers; no second model could be reached, so these are the check. The sample is stratified by the verdict of the judge (about a third each of correct, partly and wrong), drawn at random with a fixed seed, each question once, in a shuffled order. The variant that gave each answer is not shown.`,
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

const esc = (t) => String(t ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

/**
 * One simple page for the owner: per verdict the question, the expected answer, the given answer and three
 * choices. Neither the variant nor the verdict of the judge is shown; both are in the key file.
 */
export function sampleHtml(picked, questionsById) {
  const items = picked.map((r, i) => {
    const q = questionsById.get(r.id);
    const n = i + 1;
    const passages = (q?.supporting ?? [])
      .map((x) => `<blockquote>${esc(x.quote)}<br><small>${esc(String(x.doc).split("/").pop())}${x.section ? `, section: ${esc(x.section)}` : ""}</small></blockquote>`)
      .join("");
    return `<section id="s${n}" data-n="${n}"><h2>${n} of ${picked.length}</h2>
<p><b>Question</b><br>${esc(q ? q.question : "")}</p>
<p><b>Expected answer</b><br>${esc(q ? q.answer : "")}</p>
${passages ? `<details><summary>Passages the expected answer comes from</summary>${passages}</details>` : ""}
<p><b>Given answer</b><br>${esc(r.answer).replace(/\n/g, "<br>")}</p>
<p class="choices"><label><input type="radio" name="q${n}" value="correct"> 1 Correct</label>
<label><input type="radio" name="q${n}" value="partly"> 2 Partly correct</label>
<label><input type="radio" name="q${n}" value="wrong"> 3 Wrong</label></p></section>`;
  });
  const ids = JSON.stringify(picked.map((r) => r.id));
  return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Check ${picked.length} answers</title>
<style>body{font:16px/1.45 system-ui,sans-serif;max-width:46rem;margin:0 auto;padding:0 1rem 4rem}section{border-top:1px solid #ccc;padding:.5rem .6rem}section.current{background:#f3f7ff;outline:2px solid #6b93e6}label{margin-right:1.5rem;white-space:nowrap}button{font-size:1rem;margin:.3rem .5rem .3rem 0;padding:.4rem .9rem}#bar{position:sticky;top:0;background:#fff;padding:.5rem 0;border-bottom:1px solid #999;z-index:2}blockquote{margin:.4rem 0;padding:.3rem .8rem;border-left:3px solid #bbb;background:#fafafa}details{margin:.4rem 0}ul{padding-left:1.2rem}</style></head><body>
<h1>Check ${picked.length} answers</h1>
<div id="bar"><b id="count">0 of ${picked.length}</b> done &nbsp; <button type="button" id="save">Save my choices to a file</button> <button type="button" id="clear">Clear all</button></div>
<h2>What to do</h2>
<p>An AI model answered a question about some documents. For each of the ${picked.length} items below, compare the <b>given answer</b> with the <b>expected answer</b> and choose one:</p>
<ul>
<li><b>Correct (key 1):</b> the given answer contains what the expected answer says. Different words or a different order are fine. Extra details that the expected answer does not mention are fine unless they contradict it.</li>
<li><b>Partly correct (key 2):</b> it has some of the needed facts but leaves one out, is vague where the expected answer is exact, or mixes a right fact with a wrong one.</li>
<li><b>Wrong (key 3):</b> the key fact is missing or contradicts the expected answer. This includes an answer that says \"the passages do not state this\" when the expected answer exists: the model was shown only a few short passages from the documents, and a good answer has to find the fact in them.</li>
</ul>
<p>Judge only against the expected answer, not against what you know. Open "Passages the expected answer comes from" if you need the source text. You do not need to know the documents. Keys 1, 2 and 3 set the choice of the highlighted item and move to the next one; the arrow keys move without choosing. Your choices are saved in this browser as you go, the page works offline and sends nothing anywhere. When you are done, press "Save my choices to a file" and send me the file.</p>
${items.join("\n")}
<script>
(function () {
  var ids = ${ids}, total = ${picked.length}, key = "graph-search-test-verdicts-v2", cur = 1;
  var saved = {};
  try { saved = JSON.parse(localStorage.getItem(key) || "{}"); } catch (e) { saved = {}; }
  var names = { 1: "correct", 2: "partly", 3: "wrong" };
  function count() { var n = 0; for (var i = 1; i <= total; i++) if (saved["q" + i]) n++; document.getElementById("count").textContent = n + " of " + total; }
  function mark() { var all = document.querySelectorAll("section"); for (var i = 0; i < all.length; i++) all[i].className = (i + 1 === cur) ? "current" : ""; }
  function go(n) { if (n < 1 || n > total) return; cur = n; mark(); var el = document.getElementById("s" + n); if (el.scrollIntoView) el.scrollIntoView({ block: "center" }); }
  function setChoice(n, v) {
    saved["q" + n] = v; var el = document.querySelector("input[name=q" + n + "][value=" + v + "]"); if (el) el.checked = true;
    try { localStorage.setItem(key, JSON.stringify(saved)); } catch (x) {}
    count();
  }
  for (var name in saved) { var el0 = document.querySelector("input[name=" + name + "][value=" + saved[name] + "]"); if (el0) el0.checked = true; }
  count(); mark();
  document.addEventListener("change", function (e) {
    if (e.target && e.target.type === "radio") { var n = Number(e.target.name.slice(1)); cur = n; mark(); setChoice(n, e.target.value); }
  });
  document.addEventListener("click", function (e) { var s = e.target.closest && e.target.closest("section"); if (s) { cur = Number(s.getAttribute("data-n")); mark(); } });
  document.addEventListener("keydown", function (e) {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    if (e.key === "1" || e.key === "2" || e.key === "3") { setChoice(cur, names[e.key]); go(cur + 1); e.preventDefault(); }
    else if (e.key === "ArrowDown" || e.key === "j") { go(cur + 1); e.preventDefault(); }
    else if (e.key === "ArrowUp" || e.key === "k") { go(cur - 1); e.preventDefault(); }
  });
  document.getElementById("save").onclick = function () {
    var out = { saved_at: new Date().toISOString(), choices: [] };
    for (var i = 1; i <= total; i++) out.choices.push({ item: i, question: ids[i - 1], choice: saved["q" + i] || null });
    var a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([JSON.stringify(out, null, 2)], { type: "application/json" }));
    a.download = "my-choices.json"; document.body.appendChild(a); a.click(); a.remove();
  };
  document.getElementById("clear").onclick = function () {
    if (!confirm("Clear all your choices?")) return;
    saved = {}; try { localStorage.removeItem(key); } catch (x) {}
    var r = document.querySelectorAll("input[type=radio]"); for (var i = 0; i < r.length; i++) r[i].checked = false; count();
  };
})();
</script></body></html>
`;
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

/** Per variant, how many questions had another set of passages (and another order) in some repeat. */
export function passageStability(repeats) {
  if (!repeats || repeats.length < 2) return null;
  const by = new Map();
  for (const run of repeats) {
    for (const r of run) {
      if (!Array.isArray(r.context_ids)) continue;
      const key = `${r.variant}|${r.id}`;
      if (!by.has(key)) by.set(key, []);
      by.get(key).push(r.context_ids);
    }
  }
  const out = {};
  for (const [key, lists] of by) {
    const v = key.split("|")[0];
    out[v] ??= { questions: 0, other_set: 0, other_order: 0 };
    out[v].questions += 1;
    const sets = new Set(lists.map((l) => [...l].sort().join(",")));
    const orders = new Set(lists.map((l) => l.join(",")));
    if (sets.size > 1) out[v].other_set += 1;
    if (orders.size > 1) out[v].other_order += 1;
  }
  return out;
}

export function analyse(allRows, { extraction = null, run = null, repeats: allRepeats = null } = {}) {
  const options = BOOTSTRAP;
  // The guard of F: fewer than half of its answers with a search = F is not measured, no score.
  const guard = agentMeasured(allRows, allRepeats);
  const dropF = guard !== null && !guard.measured;
  const rows = dropF ? allRows.filter((r) => r.variant !== "F") : allRows;
  const repeats = dropF && allRepeats ? allRepeats.map((x) => x.filter((r) => r.variant !== "F")) : allRepeats;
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
    agent: agentActivity(allRows),
    agent_guard: guard,
    passage_stability: passageStability(allRepeats),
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
  const guard = analysis.agent_guard;
  if (guard && !guard.measured) {
    const g = analysis.agent;
    return [
      "## F, the model that searches by itself",
      "",
      `F not measured: in at least one repeat fewer than half of the F answers made a search (the lowest share is ${(guard.share_with_search * 100).toFixed(0)}%; ${g.no_search} of ${g.answers} answers of the merged run came without any search). A model that never searches is not today's search as a tool, so F has no score here and nothing is compared with it.`,
      "",
    ];
  }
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
  L.push("## Judge", "", "The judge is the same model as the one that wrote the answers: no second model could be reached. It is given the question, the reference answer, the needed facts and one answer, never the variant, and the verdicts were made in a seeded random order. A person should check the sample in verdict-page.html before the verdicts are relied on. The sample of 40 is stratified by the verdict of the judge (14 correct, 13 partly, 13 wrong), drawn at random with a fixed seed, spread over the variants, the groups and the corpora as far as possible, each question once, in a shuffled order. Agreement must therefore be reported per verdict, not as one overall rate: an overall rate over this sample says nothing about the rate over all verdicts, which are mostly correct. The sample was drawn again before anybody had judged it: the first draw (cells whose verdicts changed between repeats first, then random) held no verdict `wrong` at all, and a sample without answers the judge called wrong cannot test the judge.", "");
  L.push(`| variant | correct | partly | wrong | judge failed |`, "| --- | ---: | ---: | ---: | ---: |");
  for (const v of vs) {
    const x = analysis.verdicts[v];
    L.push(`| ${v} | ${x.correct} | ${x.partly} | ${x.wrong} | ${x.judge_failed} |`);
  }
  L.push("", `Answers without text (counted wrong, no verdict asked): ${analysis.empty_answers}.`, "");
  const ps2 = analysis.passage_stability;
  if (ps2) {
    L.push("## Passages between the repeats", "", "Questions (of those asked) whose set of passages in the prompt, and whose order of passages, was not the same in every repeat. For A to E the search has no sampling, so the number is a check of the test; F writes its own queries, so its passages can differ.", "");
    L.push("| variant | questions | another set of passages | another order |", "| --- | ---: | ---: | ---: |");
    for (const v of Object.keys(ps2).sort()) L.push(`| ${v} | ${ps2[v].questions} | ${ps2[v].other_set} | ${ps2[v].other_order} |`);
    L.push("");
  }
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
  const picked = verdictSample(rows);
  fs.writeFileSync(path.join(dir, "verdict-sample.md"), sampleMarkdown(picked, byId));
  fs.writeFileSync(path.join(dir, "verdict-page.html"), sampleHtml(picked, byId));
  fs.writeFileSync(
    path.join(dir, "verdict-page-key.json"),
    JSON.stringify(picked.map((r, i) => ({ item: i + 1, id: r.id, variant: r.variant, judge: r.verdict, reason: r.reason })), null, 2) + "\n",
  );
  console.log(`report: ${path.join(dir, "report.md")}`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main(process.argv.slice(2));
