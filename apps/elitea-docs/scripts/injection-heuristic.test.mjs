/**
 * The measured numbers of the built-in prompt-attack heuristic (ADR-0058
 * decision 3, story E1.11, issue 2352) must not go stale: the gateway's
 * corpus test records the recall and the false-positive rate in
 * services/elitea-llm-gateway/internal/guardrail/testdata/injection_corpus/floor.json,
 * and the page console/enterprise-controls/guardrail-adapters/prompt-injection.mdx
 * states both, as percentages with one decimal, with the corpus size, and
 * names the classifier adapters as the real control.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

const REPO = new URL('../../../', import.meta.url);
const FLOOR = JSON.parse(
  readFileSync(
    new URL('services/elitea-llm-gateway/internal/guardrail/testdata/injection_corpus/floor.json', REPO),
    'utf8',
  ),
);
const PAGE = readFileSync(
  new URL('../src/content/docs/console/enterprise-controls/guardrail-adapters/prompt-injection.mdx', import.meta.url),
  'utf8',
);

/** A fraction as the page writes it: a percentage with one decimal. */
const percent = (x) => `${(x * 100).toFixed(1)}%`;

/** The sentence that names the classifier adapters as the real control. */
const REAL_CONTROL =
  'A classifier adapter (Azure AI Content Safety Prompt Shields, AWS Bedrock Guardrails, Google Model Armor, Llama Guard or your own model through the HTTP adapter) is the real control.';

describe('the injection heuristic numbers', () => {
  it('reads a floor the corpus test wrote', () => {
    for (const key of ['min_recall', 'max_false_positive_rate']) {
      assert.equal(typeof FLOOR[key], 'number', `floor.json has no number ${key}`);
      assert.ok(FLOOR[key] >= 0 && FLOOR[key] <= 1, `${key} ${FLOOR[key]} is not a fraction`);
    }
    assert.ok(FLOOR.corpus_attacks > 0 && FLOOR.corpus_benign > 0, 'floor.json records no corpus size');
  });

  it('states the recall and the false-positive rate of floor.json', () => {
    const recall = `recall of **${percent(FLOOR.min_recall)}**`;
    const fpr = `false-positive rate of **${percent(FLOOR.max_false_positive_rate)}**`;
    assert.ok(PAGE.includes(recall), `the page does not state the recall; write: ${recall}`);
    assert.ok(PAGE.includes(fpr), `the page does not state the false-positive rate; write: ${fpr}`);
  });

  it('states the corpus size', () => {
    const size = `${FLOOR.corpus_attacks} attack cases and ${FLOOR.corpus_benign} benign cases`;
    assert.ok(PAGE.includes(size), `the page does not state the corpus size; write: ${size}`);
  });

  it('names the classifier adapters as the real control', () => {
    assert.ok(PAGE.includes(REAL_CONTROL), `the page lacks the sentence:\n${REAL_CONTROL}`);
  });
});
