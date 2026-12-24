import { describe, expect, it } from 'vitest';

import { refreshDecision, refreshIsStale } from './refreshReason';

describe('refreshDecision', () => {
  it('says the three healthy states without a warning', () => {
    for (const word of ['up_to_date', 'running', 'admitted']) {
      expect(refreshDecision(word)?.tone).toBe('ok');
    }
  });

  it('turns every registered refusal into a sentence that says what to do', () => {
    const registered = [
      'inventory.refresh_actor_lost_access',
      'inventory.refresh_credential_unavailable',
      'inventory.refresh_source_unsupported',
      'inventory.refresh_source_missing',
      'inventory.refresh_not_indexed',
      'inventory.refresh_confirmation_required',
      'inventory.refresh_branch_unavailable',
      'inventory.refresh_run_failed',
      'inventory.refresh_not_confirmed',
      'inventory.refresh_source_changed',
      'inventory.refresh_host_not_allowed',
      'inventory.refresh_run_stuck',
    ];
    for (const code of registered) {
      const decision = refreshDecision(code);
      expect(decision?.tone, code).toBe('refused');
      expect(decision?.text.length ?? 0, code).toBeGreaterThan(20);
      // The code itself is not the message.
      expect(decision?.text, code).not.toContain('inventory.refresh');
    }
  });

  it('counts a note older than ninety minutes, or none, as not checking', () => {
    const now = Date.parse('2026-12-23T12:00:00Z');
    expect(refreshIsStale('2026-12-23T11:50:00Z', now)).toBe(false);
    expect(refreshIsStale('2026-12-23T10:29:00Z', now)).toBe(true);
    expect(refreshIsStale('', now)).toBe(true);
    expect(refreshIsStale('not a time', now)).toBe(true);
  });

  it('shows nothing for a value this build does not know, or for none', () => {
    expect(refreshDecision('inventory.refresh_from_the_future')).toBeNull();
    expect(refreshDecision('')).toBeNull();
  });
});
