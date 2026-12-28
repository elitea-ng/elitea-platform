/**
 * The one-line summary of a circuit breaker suspension (ADR-0041 decision
 * 2): a readable rule label, the observed value and the limit, for every
 * rule the breaker writes, the fifth (guardrail_block_rate, ADR-0058 E3.10)
 * among them.
 */
import { describe, expect, it } from 'vitest';

import { breakerSummary, type ExecutionSuspensionRow, type SuspensionBreakerDetail } from './suspensions';

function breakerRow(breaker: SuspensionBreakerDetail | null): ExecutionSuspensionRow {
  return {
    id: '00000021-0000-4000-8001-000000000000',
    scope: 'agent',
    project_id: '00000003-0000-4000-8001-000000000000',
    application_id: '00000009-0000-4000-8001-000000000000',
    toolkit_type: null,
    reason: 'Circuit breaker: a guardrail blocked 12 of the last 20 runs (60 %), over the limit of 50 %.',
    actor_id: null,
    source: 'breaker',
    resume_requires: 'any_admin',
    created_at: '2026-12-07T09:00:00Z',
    cancelled_runs: 0,
    active: true,
    resumed_at: null,
    resumed_by: null,
    resume_reason: null,
    breaker,
  };
}

describe('breakerSummary', () => {
  it('labels the guardrail block rate and shows the observed value against the limit', () => {
    const line = breakerSummary(
      breakerRow({
        rule: 'guardrail_block_rate',
        observed: 60,
        threshold: 50,
        unit: 'percent',
        tier: 'high',
        window_runs: 20,
        blocked_runs: 12,
      }),
    );
    expect(line).toBe('Runs blocked by guardrails: 60 % (limit 50 %)');
  });

  it('keeps the existing rule labels', () => {
    expect(breakerSummary(breakerRow({ rule: 'error_rate', observed: 55, threshold: 50, unit: 'percent' }))).toBe(
      'Error rate: 55 % (limit 50 %)',
    );
  });

  it('shows an unknown rule by its name rather than hiding the stop', () => {
    expect(breakerSummary(breakerRow({ rule: 'future_rule', observed: 3, threshold: 2, unit: 'runs' }))).toBe(
      'future_rule: 3 (limit 2)',
    );
  });

  it('answers nothing for a suspension that is not the breaker', () => {
    expect(breakerSummary({ ...breakerRow(null), source: 'manual' })).toBeUndefined();
  });
});
