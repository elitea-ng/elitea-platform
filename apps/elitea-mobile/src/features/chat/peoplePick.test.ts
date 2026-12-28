import { addressWithChosen, canAddressAgents } from '@/features/chat/peoplePick';
import { gid } from '@/test/ids';

const people = { userIds: [gid(42)], everyone: false };

describe('addressWithChosen', () => {
  it('a chip-picked agent keeps the turn when the message mentions people', () => {
    expect(addressWithChosen([], people, gid(3), [gid(3), gid(4)])).toEqual([gid(3)]);
    expect(addressWithChosen([], { userIds: [], everyone: true }, gid(3), [gid(3), gid(4)])).toEqual([gid(3)]);
  });

  it('adds nothing without a deliberate pick (the last answerer is not an address)', () => {
    expect(addressWithChosen([], people, null, [gid(3), gid(4)])).toEqual([]);
  });

  it('a pick that is not an agent of this conversation is not an address (Main would 422)', () => {
    expect(addressWithChosen([], people, gid(9), [gid(3), gid(4)])).toEqual([]);
  });

  it('an agent named in the message wins, and a message with no mention is untouched', () => {
    expect(addressWithChosen([gid(4)], people, gid(3), [gid(3), gid(4)])).toEqual([gid(4)]);
    expect(addressWithChosen([], null, gid(3), [gid(3), gid(4)])).toEqual([]);
    expect(addressWithChosen([], { userIds: [], everyone: false }, gid(3), [gid(3), gid(4)])).toEqual([]);
  });
});

describe('canAddressAgents', () => {
  it('addresses the one agent of a mixed conversation, not of a one-person chat', () => {
    expect(canAddressAgents(1, 2)).toBe(true);
    expect(canAddressAgents(1, 0)).toBe(false);
    expect(canAddressAgents(2, 0)).toBe(true);
    expect(canAddressAgents(0, 3)).toBe(false);
  });
});
