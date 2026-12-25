import { describe, expect, it } from 'vitest';

import type { AgentTeam, AgentTeamMember } from '@/shared/api/generated/model';

import { MAX_TEAM_MEMBERS, defaultVersionOf, draftOf, draftProblem, withMember, withMemberMoved, withoutMember, writeOf, type TeamDraft } from './teamDraft';

const gid = (n: number, kind: number): string => `${String(n).padStart(8, '0')}-0000-4000-8${String(kind).padStart(3, '0')}-000000000000`;
const member = (id: string, project = 1): AgentTeamMember => ({ application_id: gid(id, 2), project_id: gid(project, 1), version_id: gid(id * 10, 3), name: `Agent ${id}` });

const team: AgentTeam = {
  id: '00000003-0000-4000-8001-000000000000',
  project_id: '00000001-0000-4000-8001-000000000000',
  name: 'Release crew',
  description: '',
  floor_policy: 'lead',
  lead_position: 2,
  members: [member('00000001-0000-4000-8001-000000000000'), member('00000002-0000-4000-8001-000000000000')],
  created_by: '00000007-0000-4000-8001-000000000000',
  created_at: '2026-11-09T10:00:00Z',
  updated_at: '2026-11-09T10:00:00Z',
};

describe('teamDraft', () => {
  it('round-trips a team with a lead to the lead policy', () => {
    const draft = draftOf(team);
    expect(draft.lead).toBe(2);
    expect(writeOf(draft)).toEqual({
      name: 'Release crew',
      description: '',
      floor_policy: 'lead',
      lead_position: 2,
      members: [member('00000001-0000-4000-8001-000000000000'), member('00000002-0000-4000-8001-000000000000')],
    });
  });

  it('writes addressed with no lead', () => {
    const write = writeOf({ name: ' Solo ', description: '', members: [member('00000001-0000-4000-8001-000000000000')], lead: 0 });
    expect(write.floor_policy).toBe('addressed');
    expect(write.lead_position).toBeNull();
    expect(write.name).toBe('Solo');
  });

  it('moves the lead with its member and clears it when the lead is removed', () => {
    const draft = { name: 'x', description: '', members: [member('00000001-0000-4000-8001-000000000000'), member('00000002-0000-4000-8001-000000000000'), member('00000003-0000-4000-8001-000000000000')], lead: 3 };
    expect(withoutMember(draft, 0).lead).toBe(2);
    expect(withoutMember(draft, 2).lead).toBe(0);
    expect(withoutMember(draft, 1).lead).toBe(2);
  });

  it('reorders a member and keeps the lead on its agent (issue 3142)', () => {
    const draft = { name: 'x', description: '', members: [member('00000001-0000-4000-8001-000000000000'), member('00000002-0000-4000-8001-000000000000'), member('00000003-0000-4000-8001-000000000000')], lead: 1 };
    const down = withMemberMoved(draft, 0, 1);
    expect(down.members.map((entry) => entry.application_id)).toEqual([gid(2, 2), gid(1, 2), gid(3, 2)]);
    expect(down.lead).toBe(2);
    const otherDown = withMemberMoved({ ...draft, lead: 2 }, 0, 1);
    expect(otherDown.lead).toBe(1);
    const up = withMemberMoved({ ...draft, lead: 2 }, 2, -1);
    expect(up.members.map((entry) => entry.application_id)).toEqual([gid(1, 2), gid(3, 2), gid(2, 2)]);
    expect(up.lead).toBe(3);
    expect(withMemberMoved(draft, 0, -1)).toBe(draft);
    expect(withMemberMoved(draft, 2, 1)).toBe(draft);
  });

  it('adds an agent once, keeps the same agent of another project, and stops at the limit', () => {
    let draft: TeamDraft = { name: 'x', description: '', members: [member('00000001-0000-4000-8001-000000000000')], lead: 0 };
    expect(withMember(draft, member('00000001-0000-4000-8001-000000000000')).members).toHaveLength(1);
    expect(withMember(draft, member('00000001-0000-4000-8001-000000000000', 2)).members).toHaveLength(2);
    for (let id = 2; id <= MAX_TEAM_MEMBERS + 2; id += 1) draft = withMember(draft, member(id));
    expect(draft.members).toHaveLength(MAX_TEAM_MEMBERS);
  });

  it('names the first broken rule', () => {
    expect(draftProblem({ name: ' ', description: '', members: [member('00000001-0000-4000-8001-000000000000')], lead: 0 })).toBe('name');
    expect(draftProblem({ name: 'x', description: '', members: [], lead: 0 })).toBe('members');
    expect(draftProblem({ name: 'a'.repeat(129), description: '', members: [member('00000001-0000-4000-8001-000000000000')], lead: 0 })).toBe('nameTooLong');
    expect(draftProblem({ name: 'x', description: '', members: [member('00000001-0000-4000-8001-000000000000')], lead: 0 })).toBeUndefined();
  });

  it('picks the default version, else base, else the first', () => {
    const version = (id: string, name: string, isDefault = false) => ({ id, name, status: 'draft', agent_type: 'classic', created_at: '', is_default: isDefault });
    expect(defaultVersionOf([version(gid(1, 3), 'base'), version(gid(2, 3), 'v2', true)])).toBe(gid(2, 3));
    expect(defaultVersionOf([version(gid(5, 3), 'v5'), version(gid(1, 3), 'base')])).toBe(gid(1, 3));
    expect(defaultVersionOf([version(gid(5, 3), 'v5')])).toBe(gid(5, 3));
    expect(defaultVersionOf([])).toBeUndefined();
  });
});
