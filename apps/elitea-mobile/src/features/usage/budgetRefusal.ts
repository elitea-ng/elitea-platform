/**
 * A turn the workspace refused because a model budget is exhausted.
 *
 * The server reports it as the run's `execution.failed` frame (and, on the
 * stored answer, `meta.error_code` next to `is_error`) with one of three
 * public codes (elitea-main runtimegrpc/output server.go, #6732):
 * - `MEMBER_BUDGET_EXHAUSTED`: the caller's own budget in the project;
 * - `PROJECT_BUDGET_EXHAUSTED`: the project's shared budget;
 * - `MODEL_BUDGET_EXHAUSTED`: a worker that could not tell the scope.
 *
 * The app shows its own plain message for each (not a raw provider error)
 * and offers the usage card, which names whose budget ran out.
 */

export type BudgetScope = 'member' | 'project' | 'unknown';

const CODES = new Map<string, BudgetScope>([
  ['MEMBER_BUDGET_EXHAUSTED', 'member'],
  ['PROJECT_BUDGET_EXHAUSTED', 'project'],
  ['MODEL_BUDGET_EXHAUSTED', 'unknown'],
]);

const MESSAGES: Record<BudgetScope, string> = {
  member: 'Your budget in this project is used up for this month. Ask a project admin to raise your limit, or wait until it resets.',
  project: "This project's shared budget is used up for this month. Ask a project admin to raise the limit, or wait until it resets.",
  unknown: 'The model budget is used up. Ask a project admin to check the budget before trying again.',
};

/** The budget a failure code names, or null for any other failure. */
export function budgetScopeOf(code: unknown): BudgetScope | null {
  return typeof code === 'string' ? (CODES.get(code) ?? null) : null;
}

export function budgetRefusalText(scope: BudgetScope): string {
  return MESSAGES[scope];
}

/**
 * A turn the model provider refused because of its own quota or billing
 * (#4904). No budget of this workspace ran out, so it is not a `BudgetScope`:
 * the app shows the provider's sentence and offers no usage card. A run that an
 * older server recorded keeps `MODEL_BUDGET_EXHAUSTED` and its budget text.
 */
export const PROVIDER_QUOTA_CODE = 'MODEL_PROVIDER_QUOTA_REFUSED';

const PROVIDER_QUOTA_MESSAGE = 'The model provider refused the request because of its own quota or billing. Ask an administrator to check the provider account.';

/** The sentence of a provider quota refusal, or null for any other failure code. */
export function providerQuotaText(code: unknown): string | null {
  return code === PROVIDER_QUOTA_CODE ? PROVIDER_QUOTA_MESSAGE : null;
}
