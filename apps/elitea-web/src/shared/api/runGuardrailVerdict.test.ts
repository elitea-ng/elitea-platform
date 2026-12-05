/**
 * runGuardrailVerdict.test.ts — the generated verdict schema accepts every
 * detector type the gateway runs. A stored verdict of a type the enum lacks
 * would fail this parse in the run view, so the built-in prompt-attack
 * heuristic (`injection_heuristic`, ADR-0058 E1.11) must be listed.
 */
import { describe, expect, it } from 'vitest';

import { RunGuardrailVerdict } from './generated/model/runGuardrailVerdict.zod';

const verdict = {
  occurred_at: '2026-12-05T10:00:00Z',
  route: '/llm/v1/chat/completions',
  stage: 'input',
  row: 'baseline',
  detector: 'injection_heuristic',
  detector_type: 'injection_heuristic',
  action: 'flag',
  outcome: 'flagged',
  fail_mode: 'open',
  labels: ['confidence:low', 'found_in:tool_result', 'origin:server', 'prompt_injection', 'slot:prompt_injection'],
  findings: 1,
  max_score: 1,
  latency_ms: 2,
  runs: 1,
};

describe('RunGuardrailVerdict', () => {
  it('parses a verdict of the injection_heuristic detector', () => {
    expect(RunGuardrailVerdict.parse(verdict).detector_type).toBe('injection_heuristic');
  });

  it('still refuses a detector type the gateway does not run', () => {
    expect(RunGuardrailVerdict.safeParse({ ...verdict, detector_type: 'not_a_detector' }).success).toBe(false);
  });
});
