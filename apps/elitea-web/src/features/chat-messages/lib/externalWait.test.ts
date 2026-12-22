import { describe, expect, it } from 'vitest';

import { CARD_KEY, CARD_KEY_2, WAIT_ID, waitFixture } from '../__tests__/externalWaitFixtures';
import {
  applyExternalWaitEvent,
  isWaitingLedgerKind,
  matchWaitsToCards,
  readExternalWaitEvent,
} from './externalWait';

const OTHER_WAIT = '20000000-0000-4000-8000-000000000002';

describe('isWaitingLedgerKind', () => {
  it('is true for external_condition and for a kind this build does not know, false for the four answerable ones and for none', () => {
    expect(isWaitingLedgerKind('external_condition')).toBe(true);
    expect(isWaitingLedgerKind('something_new')).toBe(true);
    for (const kind of ['tool_guard', 'hitl_node', 'ask_user', 'delegated_auth', '', undefined]) expect(isWaitingLedgerKind(kind)).toBe(false);
  });
});

describe('readExternalWaitEvent', () => {
  const data = { conversation_id: 'c1', root_response_id: 'r1', wait_id: WAIT_ID, last_checked_at: '2026-12-20T14:06:00Z', checks: { total: 18, running: 2, passed: 16, failed: 0 } };

  it('reads a well-formed frame', () => {
    expect(readExternalWaitEvent(JSON.stringify(data))).toEqual(data);
  });

  it('answers undefined for text that does not parse, a bad wait id and negative counts', () => {
    expect(readExternalWaitEvent('not json')).toBeUndefined();
    expect(readExternalWaitEvent(JSON.stringify({ ...data, wait_id: 'nope' }))).toBeUndefined();
    expect(readExternalWaitEvent(JSON.stringify({ ...data, checks: { total: -1, running: 0, passed: 0, failed: 0 } }))).toBeUndefined();
    expect(readExternalWaitEvent(JSON.stringify({ ...data, checks: null }))).toBeUndefined();
  });
});

describe('applyExternalWaitEvent', () => {
  const event = { wait_id: WAIT_ID, last_checked_at: '2026-12-20T14:10:00Z', checks: { total: 18, running: 0, passed: 18, failed: 0 } };

  it('folds one poll into the named wait only', () => {
    const waits = [waitFixture(), waitFixture({ wait_id: OTHER_WAIT })];
    const next = applyExternalWaitEvent(waits, event);
    expect(next[0]?.checks).toEqual(event.checks);
    expect(next[0]?.last_checked_at).toBe(event.last_checked_at);
    expect(next[1]).toBe(waits[1]);
  });

  it('fills the counts of a wait that was not polled yet', () => {
    expect(applyExternalWaitEvent([waitFixture({ checks: null, last_checked_at: null })], event)[0]?.checks).toEqual(event.checks);
  });

  it('returns the same array for an unknown wait or an event that changes nothing', () => {
    const waits = [waitFixture()];
    expect(applyExternalWaitEvent(waits, { ...event, wait_id: OTHER_WAIT })).toBe(waits);
    expect(applyExternalWaitEvent(waits, { wait_id: WAIT_ID, last_checked_at: waits[0]?.last_checked_at ?? null, checks: waits[0]?.checks ?? event.checks })).toBe(waits);
  });
});

describe('matchWaitsToCards', () => {
  it('pairs a lone card with a lone wait', () => {
    const matched = matchWaitsToCards([waitFixture()], [{ interrupt_key: CARD_KEY }]);
    expect(matched.get(CARD_KEY)?.wait_id).toBe(WAIT_ID);
  });

  it('prefers the key a wait names its card by, then the tool call', () => {
    const waits = [waitFixture({ wait_id: OTHER_WAIT, interrupt_key: CARD_KEY_2 }), waitFixture({ tool_call_id: 'call-x' })];
    const matched = matchWaitsToCards(waits, [{ interrupt_key: CARD_KEY, tool_call_id: 'call-x' }, { interrupt_key: CARD_KEY_2 }]);
    expect(matched.get(CARD_KEY_2)?.wait_id).toBe(OTHER_WAIT);
    expect(matched.get(CARD_KEY)?.wait_id).toBe(WAIT_ID);
  });

  it('pairs by agent path when nothing names the card, and leaves an unmatched card without a wait', () => {
    const waits = [waitFixture({ wait_id: OTHER_WAIT, agent_path: ['Planner', 'Builder'] })];
    const cards = [
      { interrupt_key: CARD_KEY, parent_agent_path: [{ name: 'Planner' }] },
      { interrupt_key: CARD_KEY_2, parent_agent_path: [{ name: 'Planner' }, { name: 'Builder' }] },
    ];
    const matched = matchWaitsToCards(waits, cards);
    expect(matched.get(CARD_KEY_2)?.wait_id).toBe(OTHER_WAIT);
    expect(matched.has(CARD_KEY)).toBe(false);
  });

  it('never gives one wait to two cards', () => {
    const matched = matchWaitsToCards([waitFixture()], [{ interrupt_key: CARD_KEY }, { interrupt_key: CARD_KEY_2 }]);
    expect(matched.size).toBe(1);
  });
});
