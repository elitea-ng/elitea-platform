import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { DEFAULT_FLOOR, MAX_ADDRESSED, addressedTo, firstAnswerer, floorOf, foldSideTalk, isPeopleOnly, metaWithLead, sideTalkLabel } from './floor';
import { MESSAGE_CLASS, type MessageClass } from './messageClass';

/** The id of test participant `n`. */
const pid = (n: number): string => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;

describe('floorOf', () => {
  it('reads a lead floor', () => {
    assert.deepEqual(floorOf({ floor: { policy: 'lead', lead_participant_id: pid(7) } }), { policy: 'lead', leadParticipantId: pid(7) });
  });
  it('reads anything else as the default', () => {
    for (const meta of [null, undefined, 3, {}, { floor: 'lead' }, { floor: { policy: 'lead' } }, { floor: { policy: 'lead', lead_participant_id: 7 } }, { floor: { policy: 'addressed', lead_participant_id: pid(7) } }]) {
      assert.deepEqual(floorOf(meta), DEFAULT_FLOOR);
    }
  });
});

describe('metaWithLead', () => {
  it('keeps the other keys and sets or clears the floor', () => {
    const meta = { steps_limit: 9, floor: { policy: 'lead', lead_participant_id: pid(2) } };
    assert.deepEqual(metaWithLead(meta, pid(5)), { steps_limit: 9, floor: { policy: 'lead', lead_participant_id: pid(5) } });
    assert.deepEqual(metaWithLead(meta, undefined), { steps_limit: 9 });
    assert.deepEqual(meta.floor.lead_participant_id, pid(2));
    assert.deepEqual(metaWithLead(null, pid(3)), { floor: { policy: 'lead', lead_participant_id: pid(3) } });
  });
});

describe('addressedTo', () => {
  const a = { participantId: pid(21), name: 'Analyst' };
  const r = { participantId: pid(22), name: 'Reviewer' };
  it('addresses the agents the text mentions, in the order it names them', () => {
    assert.deepEqual(addressedTo('@Reviewer and #Analyst please', [a, r]), [pid(22), pid(21)]);
    assert.deepEqual(addressedTo('#Analyst then @Reviewer', [r, a]), [pid(21), pid(22)]);
    assert.deepEqual(addressedTo('only @Analyst', [r, a]), [pid(21)]);
    assert.deepEqual(addressedTo('no one', [r, a]), []);
  });
  it('prefers the longer of two overlapping names', () => {
    const ci = { participantId: pid(31), name: 'CI' };
    const doctor = { participantId: pid(32), name: 'CI Doctor' };
    assert.deepEqual(addressedTo('@CI Doctor look', [ci, doctor]), [pid(32)]);
    assert.deepEqual(addressedTo('@CI Doctor and @CI', [ci, doctor]), [pid(32), pid(31)]);
  });
  it('matches a whole name only', () => {
    assert.deepEqual(addressedTo('@Analysts', [a]), []);
    assert.deepEqual(addressedTo('mail@Analyst', [a]), []);
    assert.deepEqual(addressedTo('(@Analyst)', [a]), [pid(21)]);
  });
  it('deduplicates, skips bad ids and caps', () => {
    assert.deepEqual(addressedTo('@Analyst', [a, a, { participantId: '', name: 'Analyst' }]), [pid(21)]);
    const many = Array.from({ length: MAX_ADDRESSED + 3 }, (_, i) => ({ participantId: pid(i + 1), name: `A${i}` }));
    assert.equal(addressedTo(many.map((x) => `@${x.name}`).join(' '), many).length, MAX_ADDRESSED);
  });
});

describe('firstAnswerer', () => {
  const agents = [
    { participantId: pid(77), name: 'Coder' },
    { participantId: pid(88), name: 'Reviewer' },
  ];
  const lead = { policy: 'lead', leadParticipantId: pid(88) } as const;
  it('answers the first addressee, else the lead, else the fallback (turntaking.Route)', () => {
    assert.equal(firstAnswerer([pid(77), pid(88)], lead, agents), pid(77));
    assert.equal(firstAnswerer([], lead, agents, pid(77)), pid(88));
    assert.equal(firstAnswerer([], DEFAULT_FLOOR, agents, pid(77)), pid(77));
    assert.equal(firstAnswerer([], DEFAULT_FLOOR, agents), undefined);
  });
  it('counts only the conversation’s agents', () => {
    assert.equal(firstAnswerer([], { policy: 'lead', leadParticipantId: pid(99) }, agents, pid(77)), pid(77));
    assert.equal(firstAnswerer([pid(99)], DEFAULT_FLOOR, agents, pid(77)), pid(77));
    assert.equal(firstAnswerer([], DEFAULT_FLOOR, agents, pid(99)), undefined);
  });
});

describe('foldSideTalk', () => {
  const row = (id: string, messageClass: MessageClass) => ({ id, messageClass });
  it('folds each run of agent-to-agent rows', () => {
    const rows = [
      row('1', MESSAGE_CLASS.Human),
      row('2', MESSAGE_CLASS.AgentToAgent),
      row('3', MESSAGE_CLASS.AgentToAgent),
      row('4', MESSAGE_CLASS.AgentToHumans),
      row('5', MESSAGE_CLASS.AgentToAgent),
    ];
    const folded = foldSideTalk(rows, (r) => r.id);
    assert.deepEqual(
      folded.map((e) => (e.kind === 'row' ? e.row.id : `${e.key}x${e.rows.length}`)),
      ['1', 'side:2x2', '4', 'side:5x1'],
    );
  });
});

describe('sideTalkLabel', () => {
  it('names the author and addressees', () => {
    assert.equal(sideTalkLabel('Analyst', ['Reviewer', '']), 'Analyst → Reviewer');
    assert.equal(sideTalkLabel('Analyst', []), 'Analyst');
  });
});

describe('isPeopleOnly', () => {
  it('is true for people with no addressed agent', () => {
    assert.equal(isPeopleOnly({ mentionedUserIds: [pid(11)] }), true);
    assert.equal(isPeopleOnly({ mentionsEveryone: true, addressedTo: [] }), true);
  });
  it('is false once an agent is addressed, or when nobody is mentioned', () => {
    assert.equal(isPeopleOnly({ mentionedUserIds: [pid(11)], addressedTo: [pid(21)] }), false);
    assert.equal(isPeopleOnly({ mentionsEveryone: true, addressedTo: [pid(21)] }), false);
    assert.equal(isPeopleOnly({}), false);
    assert.equal(isPeopleOnly({ mentionedUserIds: [], mentionsEveryone: false }), false);
  });
});
