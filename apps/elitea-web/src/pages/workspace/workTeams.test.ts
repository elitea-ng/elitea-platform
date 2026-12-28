import { describe, expect, it } from 'vitest';

import type { AgentTeam, Application } from '@/shared/api/generated/model';

import { teamChoice } from './workTeams';

const agents = [
  { id: '00000005-0000-4000-8001-000000000000', name: 'Coder' },
  { id: '00000006-0000-4000-8001-000000000000', name: 'Reviewer' },
  { id: '00000007-0000-4000-8001-000000000000', name: 'Release' },
] as unknown as Application[];

function team(extra: Partial<AgentTeam>): AgentTeam {
  return {
    id: '00000003-0000-4000-8001-000000000000',
    project_id: '00000042-0000-4000-8001-000000000000',
    name: 'Review crew',
    description: '',
    floor_policy: 'lead',
    lead_position: 2,
    members: [
      { application_id: '00000005-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', name: 'Coder' },
      { application_id: '00000006-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', version_id: '00000010-0000-4000-8001-000000000000', name: 'Reviewer' },
    ],
    created_by: '00000003-0000-4000-8001-000000000000',
    created_at: '2026-11-20T08:00:00Z',
    updated_at: '2026-11-20T08:00:00Z',
    ...extra,
  };
}

describe('teamChoice (#3053)', () => {
  it('runs a lead team with the lead as the composer agent and the others as its companions, on the pinned versions', () => {
    expect(teamChoice(team({}), '00000042-0000-4000-8001-000000000000', agents, new Set())).toEqual({
      id: '00000003-0000-4000-8001-000000000000',
      name: 'Review crew',
      team: {
        id: '00000003-0000-4000-8001-000000000000',
        name: 'Review crew',
        lead: true,
        primary: { applicationId: '00000006-0000-4000-8001-000000000000', versionId: '00000010-0000-4000-8001-000000000000', name: 'Reviewer' },
        others: [{ applicationId: '00000005-0000-4000-8001-000000000000', versionId: '00000009-0000-4000-8001-000000000000', name: 'Coder' }],
      },
    });
  });

  it('runs an addressed team with its first member as the composer agent and no lead', () => {
    const choice = teamChoice(team({ floor_policy: 'addressed', lead_position: null }), '00000042-0000-4000-8001-000000000000', agents, new Set());
    expect(choice).toMatchObject({ team: { lead: false, primary: { applicationId: '00000005-0000-4000-8001-000000000000' }, others: [{ applicationId: '00000006-0000-4000-8001-000000000000' }] } });
  });

  it('keeps the order of the other members and names a member saved without a name by its agent', () => {
    const members = [
      { application_id: '00000007-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', version_id: '00000011-0000-4000-8001-000000000000', name: '' },
      { application_id: '00000005-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', name: 'Coder' },
      { application_id: '00000006-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', version_id: '00000010-0000-4000-8001-000000000000', name: 'Reviewer' },
    ];
    const choice = teamChoice(team({ members, lead_position: 3 }), '00000042-0000-4000-8001-000000000000', agents, new Set());
    expect(choice).toMatchObject({ team: { primary: { applicationId: '00000006-0000-4000-8001-000000000000' }, others: [{ applicationId: '00000007-0000-4000-8001-000000000000', name: 'Release' }, { applicationId: '00000005-0000-4000-8001-000000000000' }] } });
  });

  it('a lead position out of the roster is no lead', () => {
    expect(teamChoice(team({ lead_position: 9 }), '00000042-0000-4000-8001-000000000000', agents, new Set())).toMatchObject({ team: { lead: false, primary: { applicationId: '00000005-0000-4000-8001-000000000000' } } });
  });

  it('does not run a team with an agent of another project, or one of this project the picker does not list', () => {
    const publicMember = team({ members: [{ application_id: '00000005-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', name: 'Coder' }, { application_id: '00000900-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000', version_id: '00000901-0000-4000-8001-000000000000', name: 'Helper' }] });
    expect(teamChoice(publicMember, '00000042-0000-4000-8001-000000000000', agents, new Set())).toEqual({ id: '00000003-0000-4000-8001-000000000000', name: 'Review crew', unavailable: 'other_project' });
    const gone = team({ members: [{ application_id: '00000005-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', name: 'Coder' }, { application_id: '00000099-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', version_id: '00000001-0000-4000-8001-000000000000', name: 'Gone' }] });
    expect(teamChoice(gone, '00000042-0000-4000-8001-000000000000', agents, new Set())).toMatchObject({ unavailable: 'not_listed' });
  });

  it('does not run a team with a pipeline (a pipeline never runs on this computer), or with no members', () => {
    expect(teamChoice(team({}), '00000042-0000-4000-8001-000000000000', agents, new Set(['00000006-0000-4000-8001-000000000000']))).toMatchObject({ unavailable: 'pipeline' });
    expect(teamChoice(team({ members: [], lead_position: null }), '00000042-0000-4000-8001-000000000000', agents, new Set())).toMatchObject({ unavailable: 'no_members' });
  });
});
