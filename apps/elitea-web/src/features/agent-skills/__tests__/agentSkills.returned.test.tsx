/**
 * Issue 3480: the skill New Skill created from the picker's "Create new" is
 * attached when the agent editor comes back with `?newSkillId=`. The page
 * reads the param; this section attaches it with the same call a manual pick
 * makes, and tells the page when it is done so the param can go.
 */
import { screen, waitFor, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AgentSkillsPanel } from '../ui/AgentSkillsPanel';
import { renderWithProviders } from './testUtils';

const BASE = '/api/v2';
const PROJECT = '2';
const VERSION = '11';

let attached: { id: number; name: string }[] = [];
let attachBodies: Record<string, unknown>[] = [];

beforeEach(() => {
  attached = [];
  attachBodies = [];
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/application_skills/prompt_lib/:projectId/:appVersionId`, () =>
      HttpResponse.json({ items: attached, total: attached.length }),
    ),
    http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, ({ params }) =>
      HttpResponse.json({
        id: Number(params['skillId']),
        name: 'Fresh skill',
        versions: [{ id: '70', name: 'base', instructions: 'x', tags: [] }],
      }),
    ),
    http.patch(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request, params }) => {
      const body = (await request.json()) as Record<string, unknown>;
      attachBodies.push(body);
      attached = [...attached, { id: Number(params['skillId']), name: 'Fresh skill' }];
      return HttpResponse.json({ skill_id: Number(params['skillId']) }, { status: 201 });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('AgentSkillsPanel — the skill "Create new" came back with (issue 3480)', () => {
  it('attaches the returned skill with its base version, then reports it handled', async () => {
    const onHandled = vi.fn();
    renderWithProviders(
      <AgentSkillsPanel
        projectId={PROJECT}
        appVersionId={VERSION}
        returnedSkillId={7}
        onReturnedSkillHandled={onHandled}
      />,
    );

    await waitFor(() => expect(onHandled).toHaveBeenCalledTimes(1));
    expect(attachBodies).toEqual([
      { has_relation: true, entity_version_id: 11, entity_type: 'agent', skill_version_id: 70 },
    ]);
    await waitFor(() => expect(screen.getByTestId('agent-skills-counter')).toHaveTextContent('1/50 skills added.'));
    expect(within(screen.getByTestId('agent-attached-skill')).getByText('Fresh skill')).toBeInTheDocument();
  });

  it('does not attach a skill that is already on this version, and still reports it handled', async () => {
    attached = [{ id: 7, name: 'Fresh skill' }];
    const onHandled = vi.fn();
    renderWithProviders(
      <AgentSkillsPanel
        projectId={PROJECT}
        appVersionId={VERSION}
        returnedSkillId={7}
        onReturnedSkillHandled={onHandled}
      />,
    );

    await waitFor(() => expect(onHandled).toHaveBeenCalledTimes(1));
    expect(attachBodies).toEqual([]);
  });

  it('attaches nothing in a read-only view', async () => {
    const onHandled = vi.fn();
    renderWithProviders(
      <AgentSkillsPanel
        projectId={PROJECT}
        appVersionId={VERSION}
        disabled
        returnedSkillId={7}
        onReturnedSkillHandled={onHandled}
      />,
    );

    await screen.findByTestId('agent-skills-counter');
    expect(attachBodies).toEqual([]);
    expect(onHandled).not.toHaveBeenCalled();
  });
});
