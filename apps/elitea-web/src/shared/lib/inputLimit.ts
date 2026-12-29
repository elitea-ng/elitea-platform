/**
 * The input a model can read under the budget a run resolves (ADR-0073), for the
 * "does not fit" warning of Keep ready on the agent page.
 *
 * It is the worker's own formula (`RequestContextBudget::resolve`, context_budget.rs), applied to
 * what the page is editing: the model's numbers, the output the agent selects (`max_tokens`) and the
 * context settings of the author. The Rust test and the test of this file read one fixture
 * (libs/rust/agent-runtime/testdata/input_limits.json), so the two cannot give different numbers.
 */

const BALANCED_TOKENS = 272_000;
const AUTO_OUTPUT_FLOOR = 1_024;
const MIN_MARGIN_TOKENS = 1_024;
const MAX_MARGIN_TOKENS = 8_192;

export interface InputLimitSource {
  /** The model's combined window, as the catalogue serves it. */
  readonly contextWindow: number;
  /** The model's output limit. */
  readonly maxOutput: number;
  /** The model's own input ceiling, when it has one. */
  readonly maxInput?: number | undefined;
  /** The output the agent selects (`max_tokens`); absent for automatic. */
  readonly selectedOutput?: number | undefined;
  /** The author's `budget_mode`; absent is balanced. */
  readonly budgetMode?: 'balanced' | 'full' | undefined;
  /** The author's explicit `max_context_tokens`, when stored. */
  readonly maxContextTokens?: number | undefined;
  /** The window or output limit is the platform's default, not the model's. */
  readonly contextWindowFallback?: boolean | undefined;
  readonly maxOutputFallback?: boolean | undefined;
}

/** The output the run reserves, or `undefined` when the worker refuses it. */
function outputReservation(source: InputLimitSource): number | undefined {
  const { maxOutput, selectedOutput } = source;
  const reservation = selectedOutput ?? Math.min(maxOutput, AUTO_OUTPUT_FLOOR);
  if (selectedOutput === 0) return undefined;
  if (reservation > maxOutput && source.maxOutputFallback !== true) return undefined;
  return reservation;
}

/** The combined window the budget selects, or `undefined` when the worker refuses it. */
function selectedTotal(source: InputLimitSource): number | undefined {
  if (source.maxContextTokens !== undefined) return source.maxContextTokens > 0 ? source.maxContextTokens : undefined;
  if (source.budgetMode !== 'full') return BALANCED_TOKENS;
  return source.contextWindowFallback === true ? undefined : source.contextWindow;
}

/** Tokens of input the run can read, or `undefined` when the worker would refuse the budget. */
export function resolveInputLimit(source: InputLimitSource): number | undefined {
  const { contextWindow, maxOutput, maxInput } = source;
  if (contextWindow <= 0 || maxOutput <= 0 || maxOutput >= contextWindow || maxInput === 0) return undefined;
  const reservation = outputReservation(source);
  const selected = selectedTotal(source);
  if (reservation === undefined || selected === undefined) return undefined;
  const total = Math.min(selected, contextWindow);
  const margin = Math.min(Math.max(Math.floor(total / 100), MIN_MARGIN_TOKENS), MAX_MARGIN_TOKENS);
  const limit = total - reservation - margin;
  if (limit <= 0) return undefined;
  return maxInput === undefined ? limit : Math.min(limit, maxInput);
}
