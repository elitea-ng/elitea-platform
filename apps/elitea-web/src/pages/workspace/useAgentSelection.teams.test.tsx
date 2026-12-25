/**
 * A saved team as the runner of a new Local work thread (#3053): the picker's team list (gated on
 * `models.teams.list`), picking a team (its lead on the team's version as the composer's agent, the other members as
 * companions on this computer, a new thread), and the thread creation that writes the lead as `meta.floor`.
 */
import { act, render, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';

import { server } from '../../test/setup';

import { selectionSeed, useAgentSelection, type AgentSelection, type SelectionSeed } from './useAgentSelection';
import { useEnsureConversation, type EnsureConversationInput, type EnsuredConversation } from './useEnsureConversation';

const BASE = '/api/v2';
const globals = globalThis as unknown as Record<string, unknown>;

const member = (applicationId: string, versionId: string, name: string, projectId = '00000042-0000-4000-8001-000000000000') => ({ application_id: applicationId, project_id: projectId, version_id: versionId, name });
const TEAMS = {
  rows: [
    { id: '00000003-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', name: 'Review crew', description: '', floor_policy: 'lead', lead_position: 2, members: [member('00000005-0000-4000-8001-000000000000', '00000009-0000-4000-8001-000000000000', 'Coder'), member('00000006-0000-4000-8001-000000000000', '00000010-0000-4000-8001-000000000000', 'Reviewer')], created_by: '00000003-0000-4000-8001-000000000000', created_at: '2026-11-20T08:00:00Z', updated_at: '2026-11-20T08:00:00Z' },
    { id: '00000004-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', name: 'Mixed crew', description: '', floor_policy: 'addressed', lead_position: null, members: [member('00000005-0000-4000-8001-000000000000', '00000009-0000-4000-8001-000000000000', 'Coder'), member('00000900-0000-4000-8001-000000000000', '00000901-0000-4000-8001-000000000000', 'Helper', '00000001-0000-4000-8001-000000000000')], created_by: '00000003-0000-4000-8001-000000000000', created_at: '2026-11-20T08:00:00Z', updated_at: '2026-11-20T08:00:00Z' },
  ],
  total: 2,
};

function serveProject(permissions: readonly string[]): void {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/00000042-0000-4000-8001-000000000000`, () => HttpResponse.json(permissions.map((name) => ({ name, enabled: true })))),
    http.get(`${BASE}/elitea_core/applications/prompt_lib/00000042-0000-4000-8001-000000000000`, ({ request }) =>
      HttpResponse.json(new URL(request.url).searchParams.get('agents_type') === 'pipeline' ? { rows: [], total: 0 } : { rows: [{ id: '00000005-0000-4000-8001-000000000000', name: 'Coder' }, { id: '00000006-0000-4000-8001-000000000000', name: 'Reviewer' }], total: 2 }),
    ),
    http.get(`${BASE}/elitea_core/application/prompt_lib/00000042-0000-4000-8001-000000000000/:id`, ({ params }) =>
      HttpResponse.json(
        String(params['id']) === '00000006-0000-4000-8001-000000000000'
          ? { id: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', versions: [{ id: '00000012-0000-4000-8001-000000000000', name: 'draft', agent_type: 'openai' }, { id: '00000010-0000-4000-8001-000000000000', name: 'base', agent_type: 'openai' }] }
          : { id: '00000005-0000-4000-8001-000000000000', name: 'Coder', versions: [{ id: '00000009-0000-4000-8001-000000000000', name: 'base', agent_type: 'openai' }] },
      ),
    ),
    http.get(`${BASE}/elitea_core/conversations/prompt_lib/00000042-0000-4000-8001-000000000000`, () => HttpResponse.json({ rows: [], total: 0 })),
    http.get(`${BASE}/elitea_core/agent_teams/prompt_lib/00000042-0000-4000-8001-000000000000`, () => HttpResponse.json(TEAMS)),
  );
}

beforeEach(() => {
  resetConfigForTests();
  globals['elitea_ui_config'] = { vite_server_url: 'https://elitea.example', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
  resetConfigForTests();
  delete globals['elitea_ui_config'];
});

function mountSelection(workspaceId = 'w-teams', seed?: SelectionSeed): { current: () => AgentSelection } {
  let latest: AgentSelection | undefined;
  function Probe(): null {
    latest = useAgentSelection(workspaceId, '00000042-0000-4000-8001-000000000000', seed);
    return null;
  }
  render(
    <AppProviders>
      <Probe />
    </AppProviders>,
  );
  return { current: () => latest as AgentSelection };
}

describe('useAgentSelection teams (#3053)', () => {
  it('lists the project\'s teams, the runnable ones with their lead, and picks one for a new thread', async () => {
    serveProject(['models.teams.list']);
    const hook = mountSelection();
    await waitFor(() => expect(hook.current().teams).toHaveLength(2));
    expect(hook.current().teams?.[1]).toEqual({ id: '00000004-0000-4000-8001-000000000000', name: 'Mixed crew', unavailable: 'other_project' });
    await waitFor(() => expect(hook.current().agentId).toBe('00000005-0000-4000-8001-000000000000'));

    act(() => hook.current().selectTeam?.('00000003-0000-4000-8001-000000000000'));
    // The lead is the composer's agent on the team's version (not its first), the other member a local companion.
    await waitFor(() => expect(hook.current().versionId).toBe('00000010-0000-4000-8001-000000000000'));
    expect(hook.current().agentId).toBe('00000006-0000-4000-8001-000000000000');
    expect(hook.current().conversationId).toBe('');
    expect(hook.current().team).toMatchObject({ id: '00000003-0000-4000-8001-000000000000', lead: true });
    expect(hook.current().companions).toEqual([{ agentId: '00000005-0000-4000-8001-000000000000', name: 'Coder', versionId: '00000009-0000-4000-8001-000000000000', agentType: '', cloud: false }]);

    // Another agent: the thread is no longer the team's.
    act(() => hook.current().selectAgent('00000005-0000-4000-8001-000000000000'));
    expect(hook.current().team).toBeUndefined();
  });

  it('leaving the team\'s new thread drops the team and the members it brought', async () => {
    serveProject(['models.teams.list']);
    const hook = mountSelection();
    await waitFor(() => expect(hook.current().teams).toHaveLength(2));
    const pick = async () => {
      act(() => hook.current().selectTeam?.('00000003-0000-4000-8001-000000000000'));
      await waitFor(() => expect(hook.current().versionId).toBe('00000010-0000-4000-8001-000000000000'));
    };
    const dropped = () => {
      expect(hook.current().team).toBeUndefined();
      expect(hook.current().companions).toEqual([]);
    };

    // An existing thread has its own agents: the team is not added to it.
    await pick();
    act(() => hook.current().selectConversation('11111111-1111-4111-8111-111111111111'));
    dropped();

    // The thread the team's first send created keeps it.
    await pick();
    act(() => hook.current().markCreated?.('22222222-2222-4222-8222-222222222222'));
    act(() => hook.current().selectConversation('22222222-2222-4222-8222-222222222222'));
    expect(hook.current().team).toMatchObject({ id: '00000003-0000-4000-8001-000000000000' });
    expect(hook.current().companions).toHaveLength(1);

    // Another lead agent: the team's other members go with the team.
    act(() => hook.current().selectConversation(''));
    await pick();
    act(() => hook.current().selectAgent('00000006-0000-4000-8001-000000000000'));
    dropped();

    // Another version of the lead is not the saved team: the members stay, the team's name and lead go.
    await pick();
    act(() => hook.current().selectVersion('00000009-0000-4000-8001-000000000000'));
    expect(hook.current().team).toBeUndefined();
    expect(hook.current().companions).toHaveLength(1);
  });

  it('Make lead before the first send swaps the composer\'s agent and a member, and the team keeps its name (#3081)', async () => {
    serveProject(['models.teams.list']);
    const hook = mountSelection();
    await waitFor(() => expect(hook.current().teams).toHaveLength(2));
    act(() => hook.current().selectTeam?.('00000003-0000-4000-8001-000000000000'));
    await waitFor(() => expect(hook.current().versionId).toBe('00000010-0000-4000-8001-000000000000'));

    act(() => hook.current().makeLead?.('00000005-0000-4000-8001-000000000000'));
    await waitFor(() => expect(hook.current().versionId).toBe('00000009-0000-4000-8001-000000000000'));
    expect(hook.current().agentId).toBe('00000005-0000-4000-8001-000000000000');
    expect(hook.current().companions).toEqual([{ agentId: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', versionId: '00000010-0000-4000-8001-000000000000', agentType: 'openai', cloud: false, versionName: 'base' }]);
    expect(hook.current().team).toMatchObject({ id: '00000003-0000-4000-8001-000000000000', name: 'Review crew', lead: true, primary: { applicationId: '00000005-0000-4000-8001-000000000000' }, others: [{ applicationId: '00000006-0000-4000-8001-000000000000' }] });

    // A cloud agent is not made lead: the composer's agent runs on this computer.
    act(() => hook.current().addCompanion?.('00000006-0000-4000-8001-000000000000', true));
    await waitFor(() => expect(hook.current().companions?.[0]?.cloud).toBe(true));
    act(() => hook.current().makeLead?.('00000006-0000-4000-8001-000000000000'));
    expect(hook.current().agentId).toBe('00000005-0000-4000-8001-000000000000');

    // A thread that exists has its lead in the conversation: nothing moves here.
    act(() => hook.current().selectConversation('33333333-3333-4333-8333-333333333333'));
    act(() => hook.current().makeLead?.('00000006-0000-4000-8001-000000000000'));
    expect(hook.current().agentId).toBe('00000005-0000-4000-8001-000000000000');
  });

  it('a worktree\'s new thread starts with the team chosen in its folder\'s new thread, not the default agent (#3128)', async () => {
    serveProject(['models.teams.list']);
    const folder = mountSelection('w-folder');
    await waitFor(() => expect(folder.current().teams).toHaveLength(2));
    act(() => folder.current().selectTeam?.('00000003-0000-4000-8001-000000000000'));
    await waitFor(() => expect(folder.current().versionId).toBe('00000010-0000-4000-8001-000000000000'));
    const seed = selectionSeed(folder.current(), '00000042-0000-4000-8001-000000000000');
    expect(seed).toBeDefined();

    // The first message moved to the worktree's own thread: another workspace, a new session, seeded.
    const worktree = mountSelection('w-worktree', seed);
    expect(worktree.current().agentId).toBe('00000006-0000-4000-8001-000000000000');
    await waitFor(() => expect(worktree.current().versions).toHaveLength(2));
    // The team's version of its lead, not the lead's first version (nor the default agent, Coder).
    expect(worktree.current().versionId).toBe('00000010-0000-4000-8001-000000000000');
    expect(worktree.current().team).toMatchObject({ id: '00000003-0000-4000-8001-000000000000', lead: true });
    expect(worktree.current().companions).toEqual([{ agentId: '00000005-0000-4000-8001-000000000000', name: 'Coder', versionId: '00000009-0000-4000-8001-000000000000', agentType: '', cloud: false }]);
    expect(worktree.current().conversationId).toBe('');
  });

  it('ignores a seed of another project', async () => {
    serveProject(['models.teams.list']);
    const seed: SelectionSeed = { projectId: '00000007-0000-4000-8001-000000000000', agentId: '00000006-0000-4000-8001-000000000000', versionId: '00000010-0000-4000-8001-000000000000', companions: [{ agentId: '00000005-0000-4000-8001-000000000000', name: 'Coder', versionId: '00000009-0000-4000-8001-000000000000', agentType: '', cloud: false }] };
    const hook = mountSelection('w-other', seed);
    await waitFor(() => expect(hook.current().agentId).toBe('00000005-0000-4000-8001-000000000000'));
    expect(hook.current().companions).toEqual([]);
  });

  it('a team that cannot run here is not picked', async () => {
    serveProject(['models.teams.list']);
    const hook = mountSelection();
    await waitFor(() => expect(hook.current().teams).toHaveLength(2));
    act(() => hook.current().selectTeam?.('00000004-0000-4000-8001-000000000000'));
    expect(hook.current().team).toBeUndefined();
  });

  it('offers no team without models.teams.list', async () => {
    serveProject([]);
    const hook = mountSelection();
    await waitFor(() => expect(hook.current().agentId).toBe('00000005-0000-4000-8001-000000000000'));
    expect(hook.current().teams).toEqual([]);
  });
});

describe('useEnsureConversation for a team thread (#3053)', () => {
  it('adds the members as Teams → Start adds them, then writes the lead keeping the thread\'s meta', async () => {
    const calls = { participants: [] as unknown[], edits: [] as unknown[] };
    server.use(
      http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', name: 'Me' })),
      http.post(`${BASE}/elitea_core/conversations/prompt_lib/00000042-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '00000077-0000-4000-8001-000000000000', uuid: 'c0ffee00-0000-4000-8000-000000000077', name: 'fix it' })),
      http.post(`${BASE}/elitea_core/participants/prompt_lib/00000042-0000-4000-8001-000000000000/00000077-0000-4000-8001-000000000000`, async ({ request }) => {
        calls.participants.push(await request.json());
        return HttpResponse.json([
          { id: '00000007-0000-4000-8001-000000000000', entity_name: 'user' },
          { id: '00000088-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000006-0000-4000-8001-000000000000' } },
          { id: '00000077-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000005-0000-4000-8001-000000000000' } },
        ]);
      }),
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/00000042-0000-4000-8001-000000000000/00000077-0000-4000-8001-000000000000`, () => HttpResponse.json({ id: '00000077-0000-4000-8001-000000000000', meta: { local_work: { folder_name: 'repo' } }, participants: [] })),
      http.put(`${BASE}/elitea_core/conversation/prompt_lib/00000042-0000-4000-8001-000000000000/00000077-0000-4000-8001-000000000000`, async ({ request }) => {
        calls.edits.push(await request.json());
        return HttpResponse.json({ id: '00000077-0000-4000-8001-000000000000' });
      }),
    );
    let ensure: ((input: EnsureConversationInput) => Promise<EnsuredConversation>) | undefined;
    let ready = false;
    function Probe(): null {
      ensure = useEnsureConversation();
      ready = useGetCurrentAuthor().isSuccess;
      return null;
    }
    render(
      <AppProviders>
        <Probe />
      </AppProviders>,
    );
    await waitFor(() => expect(ready).toBe(true));
    let ensured: EnsuredConversation | undefined;
    await act(async () => {
      ensured = await ensure?.({
        projectId: '00000042-0000-4000-8001-000000000000',
        conversationId: '',
        prompt: 'fix it',
        applicationId: '00000006-0000-4000-8001-000000000000',
        applicationName: 'Reviewer',
        versionId: '00000010-0000-4000-8001-000000000000',
        agentType: 'openai',
        folderName: 'repo',
        companions: [{ applicationId: '00000005-0000-4000-8001-000000000000', applicationName: 'Coder', versionId: '00000009-0000-4000-8001-000000000000', agentType: '', cloud: false }],
        lead: true,
      });
    });
    const floor = { policy: 'lead', lead_participant_id: '00000088-0000-4000-8001-000000000000' };
    expect(ensured).toMatchObject({ id: '00000077-0000-4000-8001-000000000000', meta: { local_work: { folder_name: 'repo' }, floor } });
    expect(calls.participants).toEqual([
      [
        { entity_name: 'user', entity_meta: { id: '00000003-0000-4000-8001-000000000000' } },
        { entity_name: 'application', entity_meta: { id: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', project_id: '00000042-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000', agent_type: 'openai', variables: [], icon_meta: {} } },
        { entity_name: 'application', entity_meta: { id: '00000005-0000-4000-8001-000000000000', name: 'Coder', project_id: '00000042-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000009-0000-4000-8001-000000000000', variables: [], icon_meta: {} } },
      ],
    ]);
    expect(calls.edits).toEqual([{ meta: { local_work: { folder_name: 'repo' }, floor } }]);
  });
});
