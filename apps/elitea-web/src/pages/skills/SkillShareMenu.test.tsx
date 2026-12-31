import { fireEvent, screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { resetBackendCapabilitiesForTests } from '@/shared/config/backendCapabilities';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { EditSkill } from './EditSkill';
import { renderSkillsRoute } from './__tests__/testRouter';

const BASE = '/api/v2';
const detail = {
  id: 'skill-1',
  project_id: 'project-1',
  name: 'Reviewer',
  description: 'Reviews code',
  type: 'skill',
  is_default: false,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  version_details: { id: 'v1', name: 'base', instructions: 'Be careful', tags: ['quality'] },
  versions: [
    { id: 'v1', name: 'base', instructions: 'Be careful', tags: ['quality'] },
    { id: 'v2', name: 'second', instructions: 'Be very careful', tags: [] },
  ],
};

let writeText: ReturnType<typeof vi.fn>;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/skill_trust/prompt_lib/:projectId/:skillId`, () =>
      HttpResponse.json({ skill_id: '00000001-0000-4000-8001-000000000000', name: 'Reviewer', foreign: false, revision: 'a'.repeat(64), state: 'not_required', history: [] }),
    ),
    http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () => HttpResponse.json(detail)),
    http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId/:versionId`, () => HttpResponse.json(detail)),
  );
  writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
});
afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
  window.history.pushState({}, '', '/');
  vi.restoreAllMocks();
});

// issue 3399: the skill page had neither the agents' Share nor the toolkits'
// Copy link. Both links must name the project (#2148).
describe('skill page Share and Copy link', () => {
  it('Share skill link copies a project-scoped link to the skill and says so', async () => {
    window.history.pushState({}, '', '/skills/all/skill-1/v2');
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await screen.findByTestId('skill-name-input');

    fireEvent.click(screen.getByRole('button', { name: 'More actions' }));
    fireEvent.click(await screen.findByText('Share skill link'));

    // The skill, not the version: it opens the default version.
    await waitFor(() =>
      expect(writeText).toHaveBeenCalledWith(`${window.location.origin}/project-1/skills/all/skill-1?name=Reviewer`),
    );
    expect(await screen.findByTestId('skill-share-notice')).toHaveTextContent('The link has been copied to the clipboard.');
    // A confirmation, not a lasting status: it goes away on its own.
    await waitFor(() => expect(screen.queryByTestId('skill-share-notice')).not.toBeInTheDocument(), { timeout: 4000 });
  });

  it('Copy link copies the page in its project, so the selected version stays in the link', async () => {
    window.history.pushState({}, '', '/skills/all/skill-1/v2');
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await screen.findByTestId('skill-name-input');

    fireEvent.click(screen.getByRole('button', { name: 'More actions' }));
    fireEvent.click(await screen.findByText('Copy link'));

    await waitFor(() => expect(writeText).toHaveBeenCalledWith(`${window.location.origin}/project-1/skills/all/skill-1/v2`));
    // The menu closes on the click; the "Copied!" label shows on the next open.
    fireEvent.click(screen.getByRole('button', { name: 'More actions' }));
    expect(await screen.findByText('Copied!')).toBeInTheDocument();
  });
});

// #4957: the version menu has a Fork that opens the dialog the agents use.
describe('skill page Fork', () => {
  it('opens the Fork dialog for the version on screen, and reads that version for the copy', async () => {
    const reads: string[] = [];
    server.use(
      getPermissionListMockHandler([{ name: PERMISSIONS.applications.fork, enabled: true }]),
      http.get(`${BASE}/elitea_core/skill_export_fork/prompt_lib/:projectId/:skillId/:versionId`, ({ request }) => {
        reads.push(new URL(request.url).pathname);
        return HttpResponse.json({ skills: [{ id: 'skill-1', name: 'Reviewer', import_uuid: 'u', versions: [{ name: 'base', instructions: 'x' }] }] });
      }),
    );
    window.history.pushState({}, '', '/skills/all/skill-1/v2');
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await screen.findByTestId('skill-name-input');

    fireEvent.click(screen.getByRole('button', { name: 'More actions' }));
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Fork' }));

    expect(await screen.findByTestId('fork-skill-files-note')).toBeInTheDocument();
    await waitFor(() => expect(reads).toHaveLength(1));
    expect(reads[0]).toMatch(/\/skill_export_fork\/prompt_lib\/[^/]+\/skill-1\/v2$/);
  });

  it('offers no Fork to a caller without the fork permission', async () => {
    server.use(getPermissionListMockHandler([]));
    window.history.pushState({}, '', '/skills/all/skill-1/v2');
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await screen.findByTestId('skill-name-input');

    fireEvent.click(screen.getByRole('button', { name: 'More actions' }));
    await screen.findByText('Copy link');
    expect(screen.queryByRole('menuitem', { name: 'Fork' })).not.toBeInTheDocument();
  });
});
