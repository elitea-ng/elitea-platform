/**
 * #4374: an attached skill's card names the version it is attached at, and an
 * editor can move the attachment to another version of the skill.
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AgentSkillsPanel } from '../ui/AgentSkillsPanel';
import { renderWithProviders } from './testUtils';

const BASE = '/api/v2';
let patches: Record<string, unknown>[] = [];
let attachedVersion = { id: '00000030-0000-4000-8001-000000000000', name: 'base' };

beforeEach(() => {
  patches = [];
  attachedVersion = { id: '00000030-0000-4000-8001-000000000000', name: 'base' };
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/application_skills/prompt_lib/:projectId/:appVersionId`, () =>
      HttpResponse.json({
        // The server's `items` half names the skill with a STRING id and no version.
        items: [{ id: '00000003-0000-4000-8001-000000000000', name: 'Reviewer', description: 'reviews code' }],
        skills: [{ skill_id: '00000003-0000-4000-8001-000000000000', version_id: attachedVersion.id, version_name: attachedVersion.name }],
        total: 1,
      }),
    ),
    http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () =>
      HttpResponse.json({
        id: '00000003-0000-4000-8001-000000000000',
        name: 'Reviewer',
        versions: [
          { id: '00000030-0000-4000-8001-000000000000', name: 'base' },
          { id: '00000031-0000-4000-8001-000000000000', name: 'v2' },
        ],
      }),
    ),
    http.patch(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request }) => {
      const body = (await request.json()) as Record<string, unknown>;
      patches.push(body);
      if (body['has_relation'] === true) {
        attachedVersion = body['skill_version_id'] === '00000031-0000-4000-8001-000000000000' ? { id: '00000031-0000-4000-8001-000000000000', name: 'v2' } : { id: '00000030-0000-4000-8001-000000000000', name: 'base' };
        return HttpResponse.json({ skill_id: '00000003-0000-4000-8001-000000000000', skill_version_id: body['skill_version_id'] }, { status: 201 });
      }
      return HttpResponse.json({ ok: true });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('attached skill version', () => {
  it('shows the attached version and moves the attachment to another one', async () => {
    const user = userEvent.setup();
    renderWithProviders(<AgentSkillsPanel projectId={'00000002-0000-4000-8001-000000000000'} appVersionId={'00000011-0000-4000-8001-000000000000'} />);

    const trigger = await screen.findByTestId('agent-skill-version-00000003-0000-4000-8001-000000000000');
    expect(trigger).toHaveTextContent('base');
    await user.click(trigger);
    await user.click(await screen.findByTestId('agent-skill-version-option-00000003-0000-4000-8001-000000000000-00000031-0000-4000-8001-000000000000'));

    await waitFor(() => expect(patches).toHaveLength(2));
    expect(patches[0]).toMatchObject({ has_relation: false, entity_version_id: '00000011-0000-4000-8001-000000000000' });
    expect(patches[1]).toMatchObject({ has_relation: true, entity_version_id: '00000011-0000-4000-8001-000000000000', skill_version_id: '00000031-0000-4000-8001-000000000000' });
    await waitFor(() => expect(screen.getByTestId('agent-skill-version-00000003-0000-4000-8001-000000000000')).toHaveTextContent('v2'));
  });

  it('shows the version but offers no switch in a read-only view', async () => {
    renderWithProviders(<AgentSkillsPanel projectId={'00000002-0000-4000-8001-000000000000'} appVersionId={'00000011-0000-4000-8001-000000000000'} disabled />);
    const label = await screen.findByTestId('agent-skill-version-00000003-0000-4000-8001-000000000000');
    expect(label).toHaveTextContent('base');
    expect(label.tagName).not.toBe('BUTTON');
  });
  it('says so when the switch is refused and the original version is back', async () => {
    const user = userEvent.setup();
    server.use(
      http.patch(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request }) => {
        const body = (await request.json()) as Record<string, unknown>;
        patches.push(body);
        if (body['has_relation'] === true && body['skill_version_id'] === '00000031-0000-4000-8001-000000000000') {
          return HttpResponse.json({ error: 'refused' }, { status: 409 });
        }
        return HttpResponse.json({ ok: true }, { status: body['has_relation'] === true ? 201 : 200 });
      }),
    );
    renderWithProviders(<AgentSkillsPanel projectId={'00000002-0000-4000-8001-000000000000'} appVersionId={'00000011-0000-4000-8001-000000000000'} />);
    await user.click(await screen.findByTestId('agent-skill-version-00000003-0000-4000-8001-000000000000'));
    await user.click(await screen.findByTestId('agent-skill-version-option-00000003-0000-4000-8001-000000000000-00000031-0000-4000-8001-000000000000'));

    expect(await screen.findByTestId('agent-skill-switch-failed')).toHaveTextContent('could not be changed');
    // detach, the refused attach, then the restore of version 30.
    expect(patches.map((body) => body['skill_version_id'])).toEqual([undefined, '00000031-0000-4000-8001-000000000000', '00000030-0000-4000-8001-000000000000']);
  });

  // The server writes version ids as strings: the attached one must still read as the current one.
  it('marks the attached version and does not switch to it again', async () => {
    const user = userEvent.setup();
    renderWithProviders(<AgentSkillsPanel projectId={'00000002-0000-4000-8001-000000000000'} appVersionId={'00000011-0000-4000-8001-000000000000'} />);
    await user.click(await screen.findByTestId('agent-skill-version-00000003-0000-4000-8001-000000000000'));
    const current = await screen.findByTestId('agent-skill-version-option-00000003-0000-4000-8001-000000000000-00000030-0000-4000-8001-000000000000');
    expect(current).toHaveClass('Mui-selected');
    await user.click(current);
    expect(patches).toEqual([]);
  });

  it('does not detach a skill whose attached version is unknown', async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${BASE}/elitea_core/application_skills/prompt_lib/:projectId/:appVersionId`, () =>
        HttpResponse.json({
          items: [{ id: '00000003-0000-4000-8001-000000000000', name: 'Reviewer', description: 'reviews code' }],
          skills: [{ skill_id: '00000003-0000-4000-8001-000000000000', version_name: 'base' }],
          total: 1,
        }),
      ),
    );
    renderWithProviders(<AgentSkillsPanel projectId={'00000002-0000-4000-8001-000000000000'} appVersionId={'00000011-0000-4000-8001-000000000000'} />);
    const label = await screen.findByTestId('agent-skill-version-00000003-0000-4000-8001-000000000000');
    expect(label.tagName).not.toBe('BUTTON');
    await user.click(label);
    expect(patches).toEqual([]);
  });

  it('clears the refused-switch notice when the skill is removed afterwards', async () => {
    const user = userEvent.setup();
    server.use(
      http.patch(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request }) => {
        const body = (await request.json()) as Record<string, unknown>;
        patches.push(body);
        if (body['has_relation'] === true && body['skill_version_id'] === '00000031-0000-4000-8001-000000000000') {
          return HttpResponse.json({ error: 'refused' }, { status: 409 });
        }
        return HttpResponse.json({ ok: true }, { status: body['has_relation'] === true ? 201 : 200 });
      }),
    );
    renderWithProviders(<AgentSkillsPanel projectId={'00000002-0000-4000-8001-000000000000'} appVersionId={'00000011-0000-4000-8001-000000000000'} />);
    await user.click(await screen.findByTestId('agent-skill-version-00000003-0000-4000-8001-000000000000'));
    await user.click(await screen.findByTestId('agent-skill-version-option-00000003-0000-4000-8001-000000000000-00000031-0000-4000-8001-000000000000'));
    expect(await screen.findByTestId('agent-skill-switch-failed')).toBeInTheDocument();

    await user.click(screen.getByTestId('agent-detach-skill-00000003-0000-4000-8001-000000000000'));
    await waitFor(() => expect(screen.queryByTestId('agent-skill-switch-failed')).not.toBeInTheDocument());
  });
});
