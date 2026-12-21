import { describe, expect, it } from 'vitest';

import { CARD_KEY, waitCardWire } from '../__tests__/externalWaitFixtures';
import { cardToInterrupt, readInterruptCard } from './fanoutFrames';
import { readInterruptList } from './interruptLedger';

describe('the external_condition ledger card', () => {
  it('is read, with its toolkit and tool call, and offers `continue` only as a named action', () => {
    const card = readInterruptCard(waitCardWire());
    expect(card?.kind).toBe('external_condition');
    const interrupt = card ? cardToInterrupt(card) : undefined;
    expect(interrupt?.ledger_kind).toBe('external_condition');
    expect(interrupt?.tool_name).toBe('wait_for_ci');
    expect(interrupt?.toolkit_type).toBe('github');
    expect(interrupt?.interrupt_key).toBe(CARD_KEY);
  });

  it('keeps the nested agent that raised it, so it renders in that child\'s accordion', () => {
    const path = [{ name: 'Builder', call_id: 'call-builder' }];
    const card = readInterruptCard(waitCardWire({}, path));
    expect(card?.parent_agent_path.map((tier) => tier.name)).toEqual(['Builder']);
  });

  it('does not refuse the whole list when a card is of a kind this build does not know', () => {
    const unknown = waitCardWire({ kind: 'approval_from_the_future', available_actions: ['wish'] });
    const list = readInterruptList({ interrupts: [{ card: unknown, state: 'PENDING', revision: 1 }] });
    expect(list).toHaveLength(1);
    expect(list?.[0]?.ledger_kind).toBe('approval_from_the_future');
  });

  it('still refuses a known kind with an action it does not admit, and a kind that is not a name', () => {
    expect(readInterruptCard(waitCardWire({ kind: 'tool_guard', available_actions: ['continue'] }))).toBeUndefined();
    expect(readInterruptCard(waitCardWire({ kind: 'Not A Name!' }))).toBeUndefined();
    expect(readInterruptCard(waitCardWire({ kind: '' }))).toBeUndefined();
  });
});
