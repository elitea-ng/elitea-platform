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
const PROJECT = '00000002-0000-4000-8001-000000000000';
const VERSION = '00000011-0000-4000-8001-000000000000';

const guid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

let attached: { id: string; name: string }[] = [];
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
        id: String(params['skillId']),
        name: 'Fresh skill',
        versions: [{ id: guid(70), name: 'base', instructions: 'x', tags: [] }],
      }),
    ),
    http.patch(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request, params }) => {
      const body = (await request.json()) as Record<string, unknown>;
      attachBodies.push(body);
      attached = [...attached, { id: String(params['skillId']), name: 'Fresh skill' }];
      return HttpResponse.json({ skill_id: String(params['skillId']) }, { status: 201 });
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
        returnedSkillId={'00000007-0000-4000-8001-000000000000'}
        onReturnedSkillHandled={onHandled}
      />,
    );

    await waitFor(() => expect(onHandled).toHaveBeenCalledTimes(1));
    expect(attachBodies).toEqual([
      { has_relation: true, entity_version_id: '00000011-0000-4000-8001-000000000000', entity_type: 'agent', skill_version_id: guid(70) },
    ]);
    await waitFor(() => expect(screen.getByTestId('agent-skills-counter')).toHaveTextContent('1/50 skills added.'));
    expect(within(screen.getByTestId('agent-attached-skill')).getByText('Fresh skill')).toBeInTheDocument();
  });

  it('does not attach a skill that is already on this version, and still reports it handled', async () => {
    attached = [{ id: guid(7), name: 'Fresh skill' }];
    const onHandled = vi.fn();
    renderWithProviders(
      <AgentSkillsPanel
        projectId={PROJECT}
        appVersionId={VERSION}
        returnedSkillId={'00000007-0000-4000-8001-000000000000'}
        onReturnedSkillHandled={onHandled}
      />,
    );

    await waitFor(() => expect(onHandled).toHaveBeenCalledTimes(1));
    expect(attachBodies).toEqual([]);
  });

  it('attaches nothing in a read-only view, but still lets the page drop the param', async () => {
    const onHandled = vi.fn();
    renderWithProviders(
      <AgentSkillsPanel
        projectId={PROJECT}
        appVersionId={VERSION}
        disabled
        returnedSkillId={'00000007-0000-4000-8001-000000000000'}
        onReturnedSkillHandled={onHandled}
      />,
    );

    await screen.findByTestId('agent-skills-counter');
    await waitFor(() => expect(onHandled).toHaveBeenCalledTimes(1));
    expect(attachBodies).toEqual([]);
  });

  it('says so instead of attaching when the agent is at the skill cap', async () => {
    attached = Array.from({ length: 50 }, (_, index) => ({ id: guid(100 + index), name: `Skill ${String(index)}` }));
    const onHandled = vi.fn();
    renderWithProviders(
      <AgentSkillsPanel
        projectId={PROJECT}
        appVersionId={VERSION}
        returnedSkillId={'00000007-0000-4000-8001-000000000000'}
        onReturnedSkillHandled={onHandled}
      />,
    );

    expect(await screen.findByTestId('agent-returned-skill-notice')).toHaveTextContent('not attached');
    expect(onHandled).toHaveBeenCalledTimes(1);
    expect(attachBodies).toEqual([]);
  });

  it('says so when the attach is refused', async () => {
    server.use(
      http.patch(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () =>
        HttpResponse.json({ error: 'refused' }, { status: 409 }),
      ),
    );
    const onHandled = vi.fn();
    renderWithProviders(
      <AgentSkillsPanel
        projectId={PROJECT}
        appVersionId={VERSION}
        returnedSkillId={'00000007-0000-4000-8001-000000000000'}
        onReturnedSkillHandled={onHandled}
      />,
    );

    expect(await screen.findByTestId('agent-returned-skill-notice')).toHaveTextContent('could not be attached');
    expect(onHandled).toHaveBeenCalledTimes(1);
  });
});
