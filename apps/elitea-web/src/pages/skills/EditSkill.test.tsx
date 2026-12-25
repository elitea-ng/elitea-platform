import type { ReactNode } from 'react';

import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { resetBackendCapabilitiesForTests } from '@/shared/config/backendCapabilities';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PageChromeProvider, useShellCrumbs } from '@/shared/ui/page-chrome';
import { server } from '@/test/setup';

import { EditSkill, skillIconVersionId, skillVersionKey, toSkillForm, toSkillIconMeta } from './EditSkill';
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

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    // A skill written in this project needs no trust (skills epic 2169, ADR-0051 amendment 1).
    http.get(`${BASE}/elitea_core/skill_trust/prompt_lib/:projectId/:skillId`, () =>
      HttpResponse.json({ skill_id: '00000001-0000-4000-8001-000000000000', name: 'Reviewer', foreign: false, revision: 'a'.repeat(64), state: 'not_required', history: [] }),
    ),
    http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () =>
      HttpResponse.json(detail),
    ),
    http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId/:versionId`, () =>
      HttpResponse.json(detail),
    ),
  );
});
afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
  vi.restoreAllMocks();
});

function CrumbProbe(): ReactNode {
  return <div data-testid="crumbs">{useShellCrumbs().map((crumb) => crumb.label).join(' / ')}</div>;
}

describe('EditSkill', () => {
  it('maps basic and versioned skill responses into editable form values', () => {
    const {
      description: _description,
      version_details: _versionDetails,
      ...skillWithVersions
    } = detail;
    const {
      version_details: _withoutVersionDetails,
      versions: _versions,
      ...skillWithoutVersions
    } = detail;
    expect(toSkillForm(undefined)).toEqual({ name: '', description: '', instructions: '', tags: [] });
    expect(toSkillForm(skillWithVersions)).toEqual({
      name: 'Reviewer',
      description: '',
      instructions: 'Be careful',
      tags: ['quality'],
    });
    expect(toSkillForm(skillWithoutVersions)).toMatchObject({ instructions: '', tags: [] });
    expect(skillVersionKey({ name: 'named', instructions: '', tags: [] })).toBe('named');
    expect(skillVersionKey({ id: '00000002-0000-4000-8001-000000000000', name: 'named', instructions: '', tags: [] })).toBe('00000002-0000-4000-8001-000000000000');
  });

  it('reads the icon out of version_details.meta.icon_meta, and refuses a half-filled one', () => {
    const withIcon = {
      ...detail,
      version_details: {
        ...detail.version_details,
        meta: { icon_meta: { name: 'skill_a.png', url: '/icons/00000007-0000-4000-8001-000000000000/skill_a.png' } },
      },
    };
    expect(toSkillIconMeta(withIcon)).toEqual({ name: 'skill_a.png', url: '/icons/00000007-0000-4000-8001-000000000000/skill_a.png' });

    // Everything the reset and the absent cases produce must read as "no icon":
    // returning a half-filled meta would draw a broken image.
    for (const iconMeta of [{}, { name: '', url: '' }, { name: 'a' }, { url: '/icons/00000007-0000-4000-8001-000000000000/a' }, null]) {
      expect(
        toSkillIconMeta({
          ...detail,
          version_details: { ...detail.version_details, meta: { icon_meta: iconMeta } },
        }),
      ).toBeNull();
    }
    expect(toSkillIconMeta(undefined)).toBeNull();
    expect(toSkillIconMeta(detail)).toBeNull();
  });

  it('binds an icon to the route version when it names one, else to the skill default', () => {
    expect(skillIconVersionId(detail, '00000009-0000-4000-8001-000000000000')).toBe('00000009-0000-4000-8001-000000000000');
    // A named (not a GUID) version cannot address a skill_versions row, so the
    // default version id is used instead of sending the name to the server.
    expect(skillIconVersionId(detail, 'base')).toBe('v1');
    expect(skillIconVersionId(detail, undefined)).toBe('v1');
    expect(skillIconVersionId(undefined, undefined)).toBeUndefined();
  });

  it('names the skill in the shell title row and draws no heading of its own', async () => {
    renderSkillsRoute(
      <PageChromeProvider>
        <EditSkill />
        <CrumbProbe />
      </PageChromeProvider>,
      '/skills/all/skill-1',
    );
    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('Reviewer'));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
  });

  it('loads the form, with no test pane (a skill is tried in a chat, ADR-0051 amendment 1)', async () => {
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    expect(await screen.findByTestId('skill-name-input')).toHaveValue('Reviewer');
    expect(screen.queryByTestId('skill-test-panel')).not.toBeInTheDocument();
    // The icon control is live now that the route family exists: the fixture
    // skill has a version id, so there is something for the bind to address.
    expect(screen.getByTestId('skill-icon-button')).toBeEnabled();
  });

  it('Test skill is Try on the saved skill, and reads "Save to try" while there are unsaved edits (A1.3)', async () => {
    const user = userEvent.setup();
    const calls: { url: string; body: unknown }[] = [];
    server.use(
      http.get(`${BASE}/configurations/models/:projectId`, () => HttpResponse.json({ items: [{ name: 'gpt-main', project_id: '00000001-0000-4000-8001-000000000000', default: true }] })),
      http.post(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, async ({ request }) => {
        calls.push({ url: 'create', body: await request.json() });
        return HttpResponse.json({ id: '00000055-0000-4000-8001-000000000000' }, { status: 201 });
      }),
      http.post(`${BASE}/elitea_core/conversation_skills/prompt_lib/:projectId/:conversationId`, async ({ request, params }) => {
        calls.push({ url: `pin:${String(params['conversationId'])}`, body: await request.json() });
        return HttpResponse.json({}, { status: 201 });
      }),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/00000007-0000-4000-8001-000000000000');
    const test = await screen.findByTestId('skill-test-button');
    expect(test).toHaveTextContent('Test skill');
    expect(test).toBeEnabled();

    await user.type(await screen.findByTestId('skill-name-input'), ' updated');
    expect(screen.getByTestId('skill-test-button')).toHaveTextContent('Save to try');
    expect(screen.getByTestId('skill-test-button')).toBeDisabled();

    await user.click(screen.getByRole('button', { name: 'Discard' }));
    await user.click(screen.getByTestId('skill-test-button'));
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[0]?.body).toMatchObject({
      participants: [{ entity_name: 'dummy', entity_meta: {}, entity_settings: { llm_settings: { model_name: 'gpt-main', model_project_id: '00000001-0000-4000-8001-000000000000' } } }],
      meta: { origin: 'skill_try' },
    });
    expect(calls[1]).toEqual({ url: 'pin:00000055-0000-4000-8001-000000000000', body: { skill_id: '00000007-0000-4000-8001-000000000000' } });
  });

  it('saves edits through the version-aware endpoint', async () => {
    const user = userEvent.setup();
    let updated = false;
    server.use(
      http.put(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () => {
        updated = true;
        return HttpResponse.json(detail);
      }),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    const name = await screen.findByTestId('skill-name-input');
    await user.type(name, ' updated');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(updated).toBe(true));
  });

  it('creates a named version from the current instructions', async () => {
    const user = userEvent.setup();
    let created: unknown;
    server.use(
      http.post(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request }) => {
        created = await request.json();
        return HttpResponse.json(detail);
      }),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    await user.click(await screen.findByRole('button', { name: 'New version' }));
    const input = screen.getByLabelText('Version name');
    await user.clear(input);
    await user.type(input, 'v3');
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() => expect(created).toMatchObject({ name: 'v3' }));
  });

  // #4372: a new version starts from the form's run settings and spec fields.
  it('sends the run settings and frontmatter of the open version with a new version', async () => {
    const user = userEvent.setup();
    let created: unknown;
    const withSettings = {
      ...detail,
      version_details: {
        ...detail.version_details,
        run_settings: { ignore_project_context: true },
        frontmatter_json: { 'user-invocable': false },
      },
    };
    server.use(
      http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () => HttpResponse.json(withSettings)),
      http.get(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId/:versionId`, () =>
        HttpResponse.json(withSettings),
      ),
      http.post(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request }) => {
        created = await request.json();
        return HttpResponse.json(detail);
      }),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    await user.click(await screen.findByRole('button', { name: 'New version' }));
    const input = screen.getByLabelText('Version name');
    await user.clear(input);
    await user.type(input, 'v3');
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() =>
      expect(created).toMatchObject({
        name: 'v3',
        run_settings: { ignore_project_context: true },
        frontmatter_json: { 'user-invocable': false },
      }),
    );
  });

  // #4389: a version holds the package files too, so it names the version it starts from.
  it('names the open version as the source of a new version', async () => {
    const user = userEvent.setup();
    let created: unknown;
    server.use(
      http.post(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request }) => {
        created = await request.json();
        return HttpResponse.json(detail);
      }),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/00000012-0000-4000-8001-000000000000');
    await user.click(await screen.findByRole('button', { name: 'New version' }));
    const input = screen.getByLabelText('Version name');
    await user.clear(input);
    await user.type(input, 'v3');
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() => expect(created).toMatchObject({ name: 'v3', source_version_id: '00000012-0000-4000-8001-000000000000' }));
  });

  it('sends no source for a version id that is not numeric', async () => {
    const user = userEvent.setup();
    let created: Record<string, unknown> = {};
    server.use(
      http.post(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, async ({ request }) => {
        created = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json(detail);
      }),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await user.click(await screen.findByRole('button', { name: 'New version' }));
    const input = screen.getByLabelText('Version name');
    await user.clear(input);
    await user.type(input, 'v3');
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() => expect(created).toMatchObject({ name: 'v3' }));
    expect(created).not.toHaveProperty('source_version_id');
  });

  // #2102: the dialog offers the next free number instead of an empty field.
  it('offers the next free version name when saving as a new version', async () => {
    const user = userEvent.setup();
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    await user.click(await screen.findByRole('button', { name: 'New version' }));
    expect(screen.getByLabelText('Version name')).toHaveValue('v1');
  });

  // #2103: a name the skill already has is refused in the dialog and Save stays off.
  it('warns about a duplicate version name and disables Confirm', async () => {
    const user = userEvent.setup();
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    await user.click(await screen.findByRole('button', { name: 'New version' }));
    const input = screen.getByLabelText('Version name');
    await user.clear(input);
    await user.type(input, 'second');
    expect(screen.getByText('Version name already exists. Please choose a different name.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Confirm' })).toBeDisabled();
  });

  it('sets the route-selected version as default', async () => {
    const user = userEvent.setup();
    let defaulted = false;
    server.use(
      http.patch(`${BASE}/elitea_core/skill_default_version/prompt_lib/:projectId/:skillId`, () => {
        defaulted = true;
        return HttpResponse.json(detail);
      }),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await user.click(await screen.findByRole('button', { name: 'Set default' }));
    await waitFor(() => expect(defaulted).toBe(true));
  });

  /* #917: the picker is `AgentPipelineVersionSelector` now, the same component
     Agents and Pipelines use — a trigger box opening a `role="menu"` of
     `role="menuitem"` rows, not a MUI `<Select>`'s combobox/option pair. */
  it('navigates when another version is selected', async () => {
    const user = userEvent.setup();
    const { router } = renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    await user.click(await screen.findByTestId('version-selector-trigger'));
    await user.click(screen.getByRole('menuitem', { name: /second/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/skills/all/skill-1/v2'));
  });

  it('discards edits and deletes the skill', async () => {
    const user = userEvent.setup();
    let deleted = false;
    server.use(
      http.delete(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () => {
        deleted = true;
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const { router } = renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    const name = await screen.findByTestId('skill-name-input');
    await user.type(name, ' changed');
    await user.click(screen.getByRole('button', { name: 'Discard' }));
    expect(name).toHaveValue('Reviewer');
    await user.click(screen.getByRole('button', { name: 'Delete' }));
    const deleteButtons = screen.getAllByRole('button', { name: 'Delete' });
    await user.click(deleteButtons[deleteButtons.length - 1]!);
    await waitFor(() => expect(deleted).toBe(true));
    await waitFor(() => expect(router.state.location.pathname).toBe('/skills/all'));
  });

  it('exports the selected skill as Markdown', async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${BASE}/elitea_core/skill_export/prompt_lib/:projectId/:skillId`, () =>
        HttpResponse.text('# Reviewer'),
      ),
    );
    vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:skill');
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => undefined);
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    await user.click(await screen.findByRole('button', { name: 'Export' }));
    await waitFor(() => expect(click).toHaveBeenCalled());
  });

  it('shows load and save failures without exposing raw server errors', async () => {
    const user = userEvent.setup();
    server.use(
      http.put(`${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId`, () =>
        HttpResponse.json({ error: 'secret' }, { status: 500 }),
      ),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    await user.type(await screen.findByTestId('skill-name-input'), ' changed');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to save');
  });

  // ---- #874: compare, restore, delete-version -----------------------------

  it('hides restore/delete-version on base, but offers compare once a second version exists', async () => {
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1');
    await screen.findByTestId('skill-name-input');
    expect(screen.getByRole('button', { name: 'Compare versions' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Restore' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete version' })).not.toBeInTheDocument();
  });

  /* elitea_issues: #5416 — opening a Skill version URL directly (this
     route's mount point, exactly what a shared link resolves to) loads that
     version rather than answering "Skill version not found": GetVersion
     (internal/infra/db/repos/skills.go) matches the numeric version id, not
     a name, so the URL shape that fails for Agents/Skills alike in the
     legacy app never diverges here. */
  it('offers restore and delete-version on a NAMED (non-base) version', async () => {
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await screen.findByTestId('skill-name-input');
    expect(screen.getByRole('button', { name: 'Restore' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Delete version' })).toBeInTheDocument();
  });

  it('compares the open version against another and shows the instructions diff', async () => {
    const user = userEvent.setup();
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await user.click(await screen.findByRole('button', { name: 'Compare versions' }));
    const modal = await screen.findByTestId('skill-compare-versions-modal');
    expect(modal).toHaveTextContent('second');
    // The picker defaults to the only other version, "base".
    expect(screen.getByTestId('skill-compare-versions-select')).toHaveValue('v1');
    // The two versions' instructions differ ("Be careful" vs "Be very careful"),
    // so the instructions field renders an actual diff, not "No differences.".
    expect(screen.getByTestId('skill-compare-diff-Instructions')).toBeInTheDocument();
  });

  it('restores a named version onto base and navigates there', async () => {
    const user = userEvent.setup();
    let restoredVersionId: string | undefined;
    server.use(
      http.post(
        `${BASE}/elitea_core/skill_version_restore/prompt_lib/:projectId/:skillId/:versionId`,
        ({ params }) => {
          restoredVersionId = params['versionId'] as string;
          return HttpResponse.json(detail);
        },
      ),
    );
    const { router } = renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await user.click(await screen.findByRole('button', { name: 'Restore' }));
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() => expect(restoredVersionId).toBe('v2'));
    await waitFor(() => expect(router.state.location.pathname).toBe('/skills/all/skill-1/v1'));
  });

  /* elitea_issues: #5459 — deleting a named skill version shows the simple
     "Delete version" confirmation (Cancel/Delete, no typed-name field) and
     names the VERSION, not the whole skill: the modal below is confirmed
     with a single click on "Delete", never a typed skill name. */
  it('deletes a named version and navigates back to base', async () => {
    const user = userEvent.setup();
    let deletedVersionId: string | undefined;
    server.use(
      http.delete(
        `${BASE}/elitea_core/skill/prompt_lib/:projectId/:skillId/:versionId`,
        ({ params }) => {
          deletedVersionId = params['versionId'] as string;
          return new HttpResponse(null, { status: 204 });
        },
      ),
    );
    const { router } = renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v2');
    await user.click(await screen.findByRole('button', { name: 'Delete version' }));
    await user.click(await screen.findByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(deletedVersionId).toBe('v2'));
    await waitFor(() => expect(router.state.location.pathname).toBe('/skills/all/skill-1/v1'));
  });

  it('switches to the Files tab and renders SkillSettingsSection on Instructions', async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${BASE}/elitea_core/skill_files/prompt_lib/:projectId/:skillId/:versionId`, () =>
        HttpResponse.json({
          files: [
            {
              path: 'references/guide.md',
              size: 10,
              sha256: 'a'.repeat(64),
              content_type: 'text/markdown',
              is_text: true,
            },
          ],
        }),
      ),
    );
    renderSkillsRoute(<EditSkill />, '/skills/all/skill-1/v1');
    expect(await screen.findByTestId('skill-settings-section')).toBeInTheDocument();
    await user.click(screen.getByTestId('skill-editor-tab-files'));
    expect(await screen.findByText('references/guide.md')).toBeInTheDocument();
  });
});
