/**
 * What the run form may say about the project's monthly budget (issue 4136).
 *
 * MISSING DATA IS NEVER "BUDGET LEFT". The server derives `remaining` from a
 * spend of 0 when no spend is recorded for the month, and says so with
 * `spend_available: false`. That is unknown here, not a full budget.
 *
 * NO PERMISSION IS SILENCE. A caller who may not read the budget, or may not
 * see its amounts, gets no line and no error.
 */
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type { ProjectBudget } from '@/shared/api/generated/model';

export type BudgetRoom =
  | { readonly kind: 'hidden' | 'unreadable' | 'unlimited' | 'unknown' }
  | { readonly kind: 'known'; readonly remaining: number };

/** True for a read the server refused because the caller may not see it. */
export function isForbidden(error: unknown): boolean {
  return error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 403;
}

export function budgetRoom(budget: ProjectBudget | undefined, error: unknown): BudgetRoom {
  if (error !== null && error !== undefined) return { kind: isForbidden(error) ? 'hidden' : 'unreadable' };
  if (budget === undefined || budget.can_see_amounts === false) return { kind: 'hidden' };
  if (budget.limit_source === 'unlimited') return { kind: 'unlimited' };
  if (!budget.spend_available || typeof budget.remaining !== 'number') return { kind: 'unknown' };
  return { kind: 'known', remaining: budget.remaining };
}
