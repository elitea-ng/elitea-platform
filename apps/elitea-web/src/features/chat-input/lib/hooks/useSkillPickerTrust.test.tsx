import { describe, expect, it } from 'vitest';

import type { ConversationSkillPin } from '@/entities/conversation-skill';

import type { ProjectSkillEntry } from './useProjectSkillList';
import { untrustedSkillIds } from './useSkillPickerTrust';
import { guid } from '@/test/guid';

const sid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

function pin(skillNumber: number, state: 'trusted' | 'untrusted'): ConversationSkillPin {
  const skillId = sid(skillNumber);
  return {
    id: guid(skillNumber),
    kind: 'project',
    skill_id: skillId,
    name: `skill ${String(skillId)}`,
    description: '',
    trust: { state },
    available: true,
    pinned_by: '00000001-0000-4000-8001-000000000000',
    pinned_at: '2026-11-18T00:00:00Z',
  };
}

function entry(id: string, untrusted?: boolean): ProjectSkillEntry {
  return { id: sid(id), name: `skill ${String(id)}`, ...(untrusted === undefined ? {} : { untrusted }) };
}

describe('untrustedSkillIds', () => {
  it("takes a pinned skill's state from its pin and the others from their listing rows", () => {
    const ids = untrustedSkillIds([pin(1, 'untrusted'), pin(3, 'trusted')], [entry('00000001-0000-4000-8001-000000000000'), entry('00000002-0000-4000-8001-000000000000', true), entry('00000003-0000-4000-8001-000000000000', true), entry('00000004-0000-4000-8001-000000000000', false), entry('00000005-0000-4000-8001-000000000000')]);
    // 3 is pinned as trusted: the pin answers, not the row. 4 and 5 are not marked.
    expect([...ids].sort()).toEqual([sid(1), sid(2)]);
  });

  it('marks nothing for rows that carry no trust state (a server before 1.63)', () => {
    expect(untrustedSkillIds([], [entry('00000007-0000-4000-8001-000000000000'), entry('00000008-0000-4000-8001-000000000000')]).size).toBe(0);
  });

  it('ignores a pin of a Marketplace listing, which names no project skill', () => {
    const { skill_id: _named, ...listing } = pin(9, 'untrusted');
    expect(untrustedSkillIds([listing], []).size).toBe(0);
  });
});
