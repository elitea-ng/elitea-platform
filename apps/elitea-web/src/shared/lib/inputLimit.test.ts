import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

import { describe, expect, it } from 'vitest';

import { resolveInputLimit, type InputLimitSource } from './inputLimit';

interface FixtureCase {
  readonly name: string;
  readonly context_window: number;
  readonly max_output: number;
  readonly max_input: number | null;
  readonly selected_output: number | null;
  readonly budget_mode: 'balanced' | 'full' | null;
  readonly max_context_tokens: number | null;
  readonly context_window_fallback: boolean;
  readonly max_output_fallback: boolean;
  readonly input_limit?: number;
}

// The worker's own test reads this file too (context_budget.rs).
const fixture = JSON.parse(
  readFileSync(resolve(process.cwd(), '../../libs/rust/agent-runtime/testdata/input_limits.json'), 'utf8'),
) as { cases: FixtureCase[]; invalid: FixtureCase[] };

function sourceOf(c: FixtureCase): InputLimitSource {
  return {
    contextWindow: c.context_window,
    maxOutput: c.max_output,
    maxInput: c.max_input ?? undefined,
    selectedOutput: c.selected_output ?? undefined,
    budgetMode: c.budget_mode ?? undefined,
    maxContextTokens: c.max_context_tokens ?? undefined,
    contextWindowFallback: c.context_window_fallback,
    maxOutputFallback: c.max_output_fallback,
  };
}

describe('resolveInputLimit', () => {
  it('has the cases of the worker', () => {
    expect(fixture.cases.length).toBeGreaterThanOrEqual(10);
    expect(fixture.invalid.length).toBeGreaterThanOrEqual(5);
  });

  it.each(fixture.cases.map((c) => [c.name, c] as const))('gives the worker number: %s', (_name, c) => {
    expect(resolveInputLimit(sourceOf(c))).toBe(c.input_limit);
  });

  it.each(fixture.invalid.map((c) => [c.name, c] as const))('gives none where the worker refuses: %s', (_name, c) => {
    expect(resolveInputLimit(sourceOf(c))).toBeUndefined();
  });

  it('is not the automatic-output number once the agent selects its output', () => {
    // The finding of the review: 128k window, 16k selected output -> 110,720, not 125,696.
    expect(resolveInputLimit({ contextWindow: 128_000, maxOutput: 16_000, selectedOutput: 16_000 })).toBe(110_720);
    expect(resolveInputLimit({ contextWindow: 128_000, maxOutput: 16_000 })).toBe(125_696);
  });
});
