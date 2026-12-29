import { resolveInputLimit } from '@/shared/lib/inputLimit';

/** What the page reads of a model's list item. */
type ModelItem = Readonly<Record<string, unknown>>;

function positive(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : undefined;
}

/**
 * The input the run of the agent being edited can read (ADR-0073): the worker's formula, applied to
 * the model of the agent AS IT STANDS ON THE PAGE, the output the agent selects there (`max_tokens`,
 * -1 or absent is automatic) and the author's context settings. Not the model's raw window, and not
 * the number of an agent that selects no output: the worker resolves the budget with both.
 *
 * `undefined` when the model is not known or the worker would refuse the budget.
 */
export function agentInputLimit(
  model: ModelItem | undefined,
  selectedMaxTokens: number | undefined,
  contextBlock: Readonly<Record<string, unknown>>,
): number | undefined {
  const contextWindow = positive(model?.['context_window']);
  const maxOutput = positive(model?.['max_output_tokens']);
  if (contextWindow === undefined || maxOutput === undefined) return undefined;
  return resolveInputLimit({
    contextWindow,
    maxOutput,
    maxInput: positive(model?.['max_input_tokens']),
    selectedOutput: positive(selectedMaxTokens),
    budgetMode: contextBlock['budget_mode'] === 'full' ? 'full' : 'balanced',
    maxContextTokens: positive(contextBlock['max_context_tokens']),
  });
}
