/**
 * Fixtures of the "wait for CI" card and its wait (ADR-0045 Amendment 1, story C3): the card as the ledger lists it
 * (PR #4126) and a wait as `GET …/external-waits` answers it.
 */
import type { ExternalWait } from '../lib/externalWait';

export const WAIT_RESPONSE = '10000000-0000-4000-8000-000000000043';
export const WAIT_ID = '20000000-0000-4000-8000-000000000001';
const WAIT_SHA = '0123abc'.padEnd(40, 'd');
export const CARD_KEY = 'a'.repeat(64);
export const CARD_KEY_2 = 'b'.repeat(64);

/** A ledger card of kind `external_condition`; `path` makes it a nested agent's. */
export function waitCardWire(
  extra: Record<string, unknown> = {},
  path: readonly { name: string; call_id: string }[] = [],
  key: string = CARD_KEY,
): Record<string, unknown> {
  const owner = path.at(-1);
  return {
    interrupt_key: key,
    interrupt_id: `wait_for_ci:${key.slice(0, 8)}`,
    kind: 'external_condition',
    available_actions: ['continue'],
    display: {
      message: 'Waiting for CI to finish.',
      guardrail_type: 'external_condition',
      tool_name: 'wait_for_ci',
      toolkit_type: 'github',
      tool_call_id: `call-${key.slice(0, 4)}`,
    },
    parent_agent_name: owner?.name ?? '',
    parent_agent_call_id: owner?.call_id ?? '',
    parent_agent_path: path,
    ...extra,
  };
}

export function waitFixture(extra: Partial<ExternalWait> = {}): ExternalWait {
  return {
    wait_id: WAIT_ID,
    state: 'waiting',
    repository: 'acme/widgets',
    pr_number: 123,
    ref: 'feature/ci',
    sha: WAIT_SHA,
    last_checked_at: '2026-12-20T14:05:00Z',
    wait_until: '2026-12-20T20:05:00Z',
    checks: { total: 18, running: 3, passed: 15, failed: 0 },
    can_continue: true,
    can_check: true,
    agent_path: [],
    ...extra,
  };
}
