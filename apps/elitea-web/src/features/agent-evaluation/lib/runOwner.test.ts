import { describe, expect, it } from 'vitest';

import { isRunOfOtherAgent } from './runOwner';

describe('isRunOfOtherAgent', () => {
  it('is false for the same GUID and for 7 against "7"', () => {
    const guid = '0b9f6a52-3c1e-4f0a-9d57-2a6c8e1b7d44';
    expect(isRunOfOtherAgent(guid, guid)).toBe(false);
    expect(isRunOfOtherAgent('00000007-0000-4000-8001-000000000000', '00000007-0000-4000-8001-000000000000')).toBe(false);
  });

  it('is true for another agent, number or GUID', () => {
    expect(isRunOfOtherAgent('0b9f6a52-3c1e-4f0a-9d57-2a6c8e1b7d44', '1c9f6a52-3c1e-4f0a-9d57-2a6c8e1b7d44')).toBe(true);
    expect(isRunOfOtherAgent('00000008-0000-4000-8001-000000000000', '7')).toBe(true);
  });

  it('is false for a run without an agent', () => {
    expect(isRunOfOtherAgent(undefined, '00000007-0000-4000-8001-000000000000')).toBe(false);
    expect(isRunOfOtherAgent(null, '00000007-0000-4000-8001-000000000000')).toBe(false);
  });
});
