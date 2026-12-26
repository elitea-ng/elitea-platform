#!/usr/bin/env node
// One line per tuning run for tuning-log.md: the settings the run changed and what it measured.
//
//   node tuning-summary.mjs RUN_DIR...
//
// Each RUN_DIR holds settings.json (only the settings the run set) and results.jsonl. Output is a markdown
// table: the retrieval recall in the prompt for multi and simple questions per variant, and, when the run
// asked the model, the correct answers (mean points, percent). Standard library only.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { GROUPS, variantsIn, mean, pairedSet, variantMeans } from "./stats.mjs";

const f1 = (x) => (Number.isFinite(x) ? x.toFixed(1) : "-");

export function overrides(settings) {
  const { name, frozen, ...rest } = settings;
  const text = Object.entries(rest).map(([k, v]) => `${k}=${v}`).join(", ");
  return text === "" ? "defaults" : text;
}

export function summaryRow(dir) {
  const rows = fs.readFileSync(path.join(dir, "results.jsonl"), "utf8").split("\n").filter((l) => l.trim() !== "").map((l) => JSON.parse(l));
  const settings = JSON.parse(fs.readFileSync(path.join(dir, "settings.json"), "utf8"));
  const here = variantsIn(rows);
  const recall = (test, field = "recall_context") =>
    here.map((v) => f1(100 * mean(rows.filter((r) => r.variant === v && test(r) && typeof r[field] === "number").map((r) => r[field])))).join(" / ");
  const judged = rows.some((r) => ["correct", "partly", "wrong"].includes(r.verdict));
  const correct = (group) => {
    if (!judged) return "-";
    const set = pairedSet(rows, group[1]);
    const m = variantMeans(set, here);
    return `${here.map((v) => f1(m[v])).join(" / ")} (n=${set.length})`;
  };
  const multi = GROUPS[0];
  const simple = GROUPS[3];
  const chunk = (g) => recall(g[1], "chunk_recall_context");
  return `| ${settings.name} | ${overrides(settings)} | ${recall(multi[1])} | ${recall(simple[1])} | ${chunk(multi)} | ${chunk(simple)} | ${correct(multi)} | ${correct(simple)} |`;
}

export function table(dirs) {
  return [
    "| run | settings changed | document recall in prompt, multi, A / B / C / D (/ E / F) | document recall, simple | chunk recall in prompt, multi | chunk recall, simple | correct, multi | correct, simple |",
    "| --- | --- | --- | --- | --- | --- | --- | --- |",
    ...dirs.map(summaryRow),
  ].join("\n");
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) console.log(table(process.argv.slice(2)));
