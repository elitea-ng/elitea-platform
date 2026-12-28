import type { ReactNode } from 'react';

import type { RouterHistory } from '@tanstack/react-router';

import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PageChromeProvider, useShellCrumbs } from '@/shared/ui/page-chrome';
import { server } from '@/test/setup';

import { CreateSkill } from './CreateSkill';
import { renderSkillsRoute } from './__tests__/testRouter';

const BASE = '/api/v2';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  // The Generate button is hidden while the draft route is unmounted — see
  // `shared/config/backendCapabilities`.
  setBackendCapabilityForTests('aiGeneration', true);
});
afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

function CrumbProbe(): ReactNode {
  return <div data-testid="crumbs">{useShellCrumbs().map((crumb) => crumb.label).join(' / ')}</div>;
}

describe('CreateSkill', () => {
  it('names itself "New Skill" in the shell title row and draws no heading of its own', async () => {
    renderSkillsRoute(
      <PageChromeProvider>
        <CreateSkill />
        <CrumbProbe />
      </PageChromeProvider>,
      '/skills/create',
    );
    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('New Skill'));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
  });

  /* elitea_issues: #5399 — saving with Instructions empty shows inline
     "Instructions are required." validation, never a raw backend error;
     the mutation is never even sent (no request mock is registered here). */
  it('validates incomplete drafts before sending', async () => {
    const user = userEvent.setup();
    renderSkillsRoute(<CreateSkill />, '/skills/create');
    await user.type(await screen.findByTestId('skill-name-input'), 'Reviewer');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(screen.getByText('Description is required.')).toBeInTheDocument();
    expect(screen.getByText('Instructions are required.')).toBeInTheDocument();
  });

  it('creates a base skill and navigates to its editor', async () => {
    const user = userEvent.setup();
    server.use(
      http.post(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, () =>
        HttpResponse.json({
          id: 'skill-1',
          project_id: 'project-1',
          name: 'Reviewer',
          type: 'skill',
          is_default: false,
          created_at: '2026-01-01T00:00:00Z',
          updated_at: '2026-01-01T00:00:00Z',
        }),
      ),
    );
    const { router } = renderSkillsRoute(<CreateSkill />, '/skills/create');
    await user.type(await screen.findByTestId('skill-name-input'), 'Reviewer');
    await user.type(screen.getByTestId('skill-description-input'), 'Review code');
    await user.type(screen.getByTestId('skill-instructions-input'), 'Be careful');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/skills/all/skill-1'));
  });

  it('cancels back to the list, even before anything is typed', async () => {
    const user = userEvent.setup();
    const { router } = renderSkillsRoute(<CreateSkill />, '/skills/create');
    await screen.findByTestId('skill-name-input');
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/skills/all'));
  });

  it('uses an AI-generated draft in the create form', async () => {
    const user = userEvent.setup();
    server.use(
      http.post(`${BASE}/elitea_core/generate_skill_draft/prompt_lib/:projectId`, () =>
        HttpResponse.json({
          name: 'Generated',
          description: 'Generated description',
          instructions: 'Generated instructions',
          tags: ['ai'],
        }),
      ),
    );
    renderSkillsRoute(<CreateSkill />, '/skills/create');
    await user.click(await screen.findByRole('button', { name: 'Generate with AI' }));
    await user.type(screen.getByLabelText('What should this skill do?'), 'Review code');
    await user.click(screen.getByRole('button', { name: 'Generate' }));
    await user.click(await screen.findByRole('button', { name: 'Use draft' }));
    expect(screen.getByTestId('skill-name-input')).toHaveValue('Generated');
  });

  it('shows a safe error when creation fails', async () => {
    const user = userEvent.setup();
    server.use(
      http.post(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, () =>
        HttpResponse.json({ error: 'internal details' }, { status: 500 }),
      ),
    );
    renderSkillsRoute(<CreateSkill />, '/skills/create');
    await user.type(await screen.findByTestId('skill-name-input'), 'Reviewer');
    await user.type(screen.getByTestId('skill-description-input'), 'Review code');
    await user.type(screen.getByTestId('skill-instructions-input'), 'Be careful');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to create');
  });

  // Issue 3480: "Create new" in an agent's Skills picker opens this page with
  // the agent's address; Save goes back there with the new skill's id.
  describe('opened from an agent (issue 3480)', () => {
    const fromAgent = `/skills/create?return_url=${encodeURIComponent('/agents/all/00000005-0000-4000-8001-000000000000?view=x')}&source_application_id=5`;

    it('returns to the agent with newSkillId after Save', async () => {
      const user = userEvent.setup();
      server.use(
        http.post(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, () =>
          HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000', project_id: 'project-1', name: 'Reviewer', type: 'skill', is_default: false }),
        ),
      );
      const { router } = renderSkillsRoute(<CreateSkill />, fromAgent);
      await user.type(await screen.findByTestId('skill-name-input'), 'Reviewer');
      await user.type(screen.getByTestId('skill-description-input'), 'Review code');
      await user.type(screen.getByTestId('skill-instructions-input'), 'Be careful');
      await user.click(screen.getByRole('button', { name: 'Save' }));
      await waitFor(() => expect(router.state.location.pathname).toBe('/agents/all/00000005-0000-4000-8001-000000000000'));
      const search = new URLSearchParams(router.state.location.searchStr);
      expect(search.get('newSkillId')).toBe('00000042-0000-4000-8001-000000000000');
      expect(search.get('view')).toBe('x');
    });

    it('returns to the agent without a skill on Cancel', async () => {
      const user = userEvent.setup();
      const { router } = renderSkillsRoute(<CreateSkill />, fromAgent);
      await screen.findByTestId('skill-name-input');
      await user.click(screen.getByRole('button', { name: 'Cancel' }));
      await waitFor(() => expect(router.state.location.pathname).toBe('/agents/all/00000005-0000-4000-8001-000000000000'));
      expect(new URLSearchParams(router.state.location.searchStr).get('newSkillId')).toBeNull();
    });

    it('keeps the deployment base path on the way back to the agent', async () => {
      const user = userEvent.setup();
      server.use(
        http.post(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, () =>
          HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000', project_id: 'project-1', name: 'Reviewer', type: 'skill', is_default: false }),
        ),
      );
      const { router } = renderSkillsRoute(<CreateSkill />, `/app${fromAgent}`, 'project-1', '/app');
      await user.type(await screen.findByTestId('skill-name-input'), 'Reviewer');
      await user.type(screen.getByTestId('skill-description-input'), 'Review code');
      await user.type(screen.getByTestId('skill-instructions-input'), 'Be careful');
      await user.click(screen.getByRole('button', { name: 'Save' }));
      await waitFor(() => expect(router.state.location.pathname).toBe('/agents/all/00000005-0000-4000-8001-000000000000'));
      expect((router.history as RouterHistory).location.pathname).toBe('/app/agents/all/00000005-0000-4000-8001-000000000000');
    });

    it('ignores a return address outside the app and lands on the new skill', async () => {
      const user = userEvent.setup();
      server.use(
        http.post(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, () =>
          HttpResponse.json({ id: 'skill-9', project_id: 'project-1', name: 'Reviewer', type: 'skill', is_default: false }),
        ),
      );
      const { router } = renderSkillsRoute(
        <CreateSkill />,
        `/skills/create?return_url=${encodeURIComponent('//example.com/agents')}&source_application_id=5`,
      );
      await user.type(await screen.findByTestId('skill-name-input'), 'Reviewer');
      await user.type(screen.getByTestId('skill-description-input'), 'Review code');
      await user.type(screen.getByTestId('skill-instructions-input'), 'Be careful');
      await user.click(screen.getByRole('button', { name: 'Save' }));
      await waitFor(() => expect(router.state.location.pathname).toBe('/skills/all/skill-9'));
    });
  });
});
