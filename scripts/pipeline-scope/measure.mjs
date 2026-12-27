#!/usr/bin/env node
// Measures the scope budget of Edit with AI (ADR-0037 amendment 1, decision 5).
//
// The first value of the budget is 48 KiB (pipelinedraft.DefaultScopeBudget).
// It was chosen without calling a model, so it is a starting value. This script
// has two parts.
//
//   1. Size table (no model needed): for each case in cases.json and each
//      budget, would the pipeline go whole or as a skeleton, and how many bytes
//      of node text would the model be sent?
//        node scripts/pipeline-scope/measure.mjs
//
//   2. Quality pass (needs a model, run by a person): for each case save the
//      generated pipeline (--emit writes the YAML files), call the real route
//      POST /edit_pipeline_draft with the case's request and selected_node_ids
//      at each budget, and count (a) answers whose operations stayed inside the
//      scope and touched exactly expect_touched, (b) answers refused as out of
//      scope. Pick the smallest budget at which (a) does not fall below the
//      whole-pipeline run. Then change DefaultScopeBudget and say so in the
//      ADR.
//        node scripts/pipeline-scope/measure.mjs --emit ./out
//
// The generated pipeline has the same shape as the Go test fixture: a chain of
// llm nodes whose text is padded to node_bytes.

import { readFileSync, writeFileSync, mkdirSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const set = JSON.parse(readFileSync(join(here, 'cases.json'), 'utf8'));

const id = (n) => `s${String(n).padStart(3, '0')}`;

export function generate({ nodes, node_bytes }) {
  const filler = 'Explain the step in detail. ';
  const lines = ['state:', '  text: {type: str, value: hello}', '  summary: {type: str}', 'entry_point: s000', 'nodes:'];
  const nodeText = [];
  for (let i = 0; i < nodes; i += 1) {
    const next = i + 1 < nodes ? id(i + 1) : 'END';
    const pad = filler.repeat(Math.max(1, Math.round(node_bytes / filler.length)));
    const block = [
      `- id: ${id(i)}`,
      '  type: llm',
      '  input: [text]',
      '  input_mapping:',
      `    task: {type: fstring, value: "${pad} {text}"}`,
      '  output: [summary]',
      `  transition: ${next}`,
    ].join('\n');
    nodeText.push(block);
  }
  return { yaml: `${lines.join('\n')}\n${nodeText.join('\n')}\n`, nodeText };
}

function scopeFor(total, selectedIdx) {
  const full = new Set();
  for (const at of selectedIdx) {
    for (const near of [at - 1, at, at + 1]) {
      if (near >= 0 && near < total) full.add(near);
    }
  }
  return full;
}

const emit = process.argv.includes('--emit') ? process.argv[process.argv.indexOf('--emit') + 1] : null;
const rows = [];
for (const testCase of set.cases) {
  const { yaml, nodeText } = generate(testCase);
  if (emit) {
    mkdirSync(emit, { recursive: true });
    writeFileSync(join(emit, `${testCase.name}.yaml`), yaml);
  }
  const selectedIdx = testCase.selected.map((name) => Number(name.slice(1)));
  const full = scopeFor(nodeText.length, selectedIdx);
  const fullBytes = [...full].reduce((sum, at) => sum + nodeText[at].length, 0);
  const skeletonBytes = (nodeText.length - full.size) * 28;
  for (const kib of set.budgets_kib) {
    const whole = yaml.length <= kib * 1024;
    rows.push({
      case: testCase.name,
      nodes: nodeText.length,
      yaml_bytes: yaml.length,
      budget_kib: kib,
      mode: whole ? 'whole' : 'skeleton',
      sent_nodes: whole ? nodeText.length : full.size,
      sent_bytes: whole ? yaml.length : fullBytes + skeletonBytes,
    });
  }
}
console.table(rows);
