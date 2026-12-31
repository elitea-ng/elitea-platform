/**
 * The Fork of ONE skill and of ONE toolkit (#4957, #4978): the same dialog as an
 * agent's, a document with no agent in it, and the copy opened by "Got it".
 * Each test asserts the request that reached the server, not that a button exists.
 */
import type { ReactElement } from 'react';

import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { useForkFlow, type ForkFlowParams } from '../ui/useForkFlow';
import { renderWithProviders } from './testUtils';

const BASE = '/api/v2';
const SOURCE = '00000002-0000-4000-8001-000000000000';
const TEAM = '00000005-0000-4000-8001-000000000000';
const VIEW_ONLY = '00000006-0000-4000-8001-000000000000';
const SKILL = '00000021-0000-4000-8001-000000000000';
const SKILL_VERSION = '00000022-0000-4000-8001-000000000000';
const TOOLKIT = '00000031-0000-4000-8001-000000000000';
const COPY = '00000041-0000-4000-8001-000000000000';
const SOURCE_UUID = '9d1c2a6e-1111-5111-8111-000000000001';
const SECRET = 'sk-live-do-not-send';

interface Call {
  readonly url: string;
  readonly body: unknown;
}

let reads: Call[] = [];
let writes: Call[] = [];

function Harness(props: Omit<ForkFlowParams, 'projectId' | 'projects' | 'link'> & { readonly kind: ForkFlowParams['kind']; readonly link: ForkFlowParams['link'] }): ReactElement {
  const fork = useForkFlow({
    ...props,
    projectId: SOURCE,
    projects: [
      { id: TEAM, name: 'Team' },
      { id: VIEW_ONLY, name: 'Reading only' },
    ],
  });
  return (
    <>
      <button type="button" onClick={fork.start}>
        Start fork
      </button>
      {fork.dialog}
    </>
  );
}

/** What the target projects allow: Team lets the caller create agents, skills and toolkits; Reading only lets none. */
function grants(): void {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/${VIEW_ONLY}`, () => HttpResponse.json([{ name: PERMISSIONS.applications.list, enabled: true }])),
    getPermissionListMockHandler([
      { name: PERMISSIONS.applications.create, enabled: true },
      { name: PERMISSIONS.skills.create, enabled: true },
      { name: PERMISSIONS.toolkits.create, enabled: true },
    ]),
  );
}

beforeEach(() => {
  reads = [];
  writes = [];
  configureGeneratedClient({ baseUrl: BASE });
  grants();
  server.use(
    http.get(`${BASE}/elitea_core/skill_export_fork/prompt_lib/:projectId/:skillId/:versionId`, ({ request }) => {
      reads.push({ url: request.url, body: null });
      return HttpResponse.json({
        skills: [
          {
            id: SKILL,
            name: 'Review helper',
            description: 'Reviews a change.',
            owner_id: SOURCE,
            project_id: SOURCE,
            import_uuid: SOURCE_UUID,
            versions: [{ id: SKILL_VERSION, name: 'base', instructions: 'Read the change.', tags: [] }],
          },
        ],
      });
    }),
    http.get(`${BASE}/elitea_core/export_toolkit/prompt_lib/:projectId/:toolkitId`, ({ request }) => {
      reads.push({ url: request.url, body: null });
      return HttpResponse.json({
        id: TOOLKIT,
        name: 'Tracker',
        type: 'github',
        description: 'Issues.',
        settings: { base_url: 'https://example.test', selected_tools: ['search'] },
        env_vars: [{ name: 'API_KEY', value: SECRET }],
        meta: { owner: 'someone' },
        forked: true,
      });
    }),
    http.post(`${BASE}/elitea_core/fork/prompt_lib/:projectId`, async ({ request }) => {
      writes.push({ url: request.url, body: await request.json() });
      return HttpResponse.json({ result: { agents: [], skills: [{ id: COPY, name: 'Review helper' }], toolkits: [{ id: COPY, name: 'Tracker', type: 'github' }] }, errors: {} }, { status: 201 });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

async function chooseTeamAndFork(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.click(screen.getByRole('button', { name: 'Start fork' }));
  await waitFor(() => expect(screen.queryByTestId('fork-preview-loading')).not.toBeInTheDocument());
  await user.click(screen.getByRole('combobox'));
  await user.click(await screen.findByRole('option', { name: 'Team' }));
  await user.click(screen.getByRole('button', { name: 'Fork' }));
}

describe('fork of one skill', () => {
  it('reads the version on screen and writes a body with no agent and a key of its own', async () => {
    const user = userEvent.setup();
    const openCopy = vi.fn();
    renderWithProviders(<Harness kind="skill" entityId={SKILL} entityName="Review helper" versionId={SKILL_VERSION} link="skills" openCopy={openCopy} />);
    await chooseTeamAndFork(user);

    await waitFor(() => expect(writes).toHaveLength(1));
    expect(reads[0]?.url).toContain(`/skill_export_fork/prompt_lib/${SOURCE}/${SKILL}/${SKILL_VERSION}`);
    expect(writes[0]?.url).toContain(`/fork/prompt_lib/${TEAM}`);
    const body = writes[0]?.body as { applications: unknown[]; skills: Array<{ name: string; import_uuid: string }> };
    expect(body.applications).toEqual([]);
    expect(body.skills).toHaveLength(1);
    expect(body.skills[0]?.name).toBe('Review helper');
    // The source's key would meet the row of an earlier copy, or of the source itself.
    expect(body.skills[0]?.import_uuid).toBeTruthy();
    expect(body.skills[0]?.import_uuid).not.toBe(SOURCE_UUID);

    // Fork Complete, then Got it opens the copy in the target project.
    await user.click(await screen.findByTestId('fork-complete-got-it'));
    expect(openCopy).toHaveBeenCalledTimes(1);
    expect(openCopy.mock.calls[0]?.[0]).toContain(`/${TEAM}/skills/all/${COPY}`);
  });

  it('offers only the projects where the caller can create agents and skills', async () => {
    const user = userEvent.setup();
    renderWithProviders(<Harness kind="skill" entityId={SKILL} entityName="Review helper" versionId={SKILL_VERSION} link="skills" />);
    await user.click(screen.getByRole('button', { name: 'Start fork' }));
    await waitFor(() => expect(screen.queryByTestId('fork-projects-checking')).not.toBeInTheDocument());
    await user.click(screen.getByRole('combobox'));
    expect(await screen.findByRole('option', { name: 'Team' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'Reading only' })).not.toBeInTheDocument();
  });

  it('says that package files are not copied, and lists no skills to untick', async () => {
    const user = userEvent.setup();
    renderWithProviders(<Harness kind="skill" entityId={SKILL} entityName="Review helper" versionId={SKILL_VERSION} link="skills" />);
    await user.click(screen.getByRole('button', { name: 'Start fork' }));
    expect(await screen.findByTestId('fork-skill-files-note')).toHaveTextContent('Package files are not copied');
    expect(screen.queryByTestId('fork-skills')).not.toBeInTheDocument();
    expect(screen.getByTestId('fork-entity-name')).toHaveTextContent('Review helper');
  });

  it('reads the default version when the page names none', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/skill_export_fork/prompt_lib/:projectId/:skillId`, ({ request }) => {
        reads.push({ url: request.url, body: null });
        return HttpResponse.json({ skills: [{ id: SKILL, name: 'Review helper', import_uuid: SOURCE_UUID, versions: [{ name: 'base', instructions: 'x' }] }] });
      }),
    );
    const user = userEvent.setup();
    renderWithProviders(<Harness kind="skill" entityId={SKILL} entityName="Review helper" link="skills" />);
    await chooseTeamAndFork(user);
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(reads[0]?.url).toMatch(/skill_export_fork\/prompt_lib\/[^/]+\/[^/]+$/);
  });
});

describe('fork of one toolkit', () => {
  it('sends the name, type, description and settings only, to the chosen project', async () => {
    const user = userEvent.setup();
    const openCopy = vi.fn();
    renderWithProviders(<Harness kind="toolkit" entityId={TOOLKIT} entityName="Tracker" link="toolkits" openCopy={openCopy} />);
    await chooseTeamAndFork(user);

    await waitFor(() => expect(writes).toHaveLength(1));
    expect(reads[0]?.url).toContain(`/export_toolkit/prompt_lib/${SOURCE}/${TOOLKIT}`);
    expect(writes[0]?.url).toContain(`/fork/prompt_lib/${TEAM}`);
    expect(writes[0]?.body).toEqual({
      applications: [],
      toolkits: [{ name: 'Tracker', type: 'github', description: 'Issues.', settings: { base_url: 'https://example.test', selected_tools: ['search'] } }],
    });
    // Neither the variables of the source nor its meta travel with the copy.
    expect(JSON.stringify(writes[0]?.body)).not.toContain(SECRET);

    await user.click(await screen.findByTestId('fork-complete-got-it'));
    expect(openCopy.mock.calls[0]?.[0]).toContain(`/${TEAM}/toolkits/all/${COPY}`);
  });

  it('opens an MCP copy on the MCP list', async () => {
    const user = userEvent.setup();
    const openCopy = vi.fn();
    renderWithProviders(<Harness kind="toolkit" entityId={TOOLKIT} entityName="Tracker" link="mcps" openCopy={openCopy} />);
    await chooseTeamAndFork(user);
    await user.click(await screen.findByTestId('fork-complete-got-it'));
    expect(openCopy.mock.calls[0]?.[0]).toContain(`/${TEAM}/mcps/all/${COPY}`);
  });

  it('says that credentials are not copied and offers no project without the toolkit create permission', async () => {
    server.use(
      getPermissionListMockHandler([
        { name: PERMISSIONS.applications.create, enabled: true },
        { name: PERMISSIONS.skills.create, enabled: true },
      ]),
    );
    const user = userEvent.setup();
    renderWithProviders(<Harness kind="toolkit" entityId={TOOLKIT} entityName="Tracker" link="toolkits" />);
    await user.click(screen.getByRole('button', { name: 'Start fork' }));
    expect(await screen.findByTestId('fork-credentials-note')).toHaveTextContent('Credentials of toolkits are not copied');
    await waitFor(() => expect(screen.queryByTestId('fork-projects-checking')).not.toBeInTheDocument());
    expect(await screen.findByTestId('fork-no-projects')).toBeInTheDocument();
  });

  it('shows the refusal of the server and writes nothing when the caller may not create there', async () => {
    server.use(http.post(`${BASE}/elitea_core/fork/prompt_lib/:projectId`, () => HttpResponse.json({ error: 'insufficient permissions' }, { status: 403 })));
    const user = userEvent.setup();
    const onError = vi.fn();
    renderWithProviders(<Harness kind="toolkit" entityId={TOOLKIT} entityName="Tracker" link="toolkits" onError={onError} />);
    await chooseTeamAndFork(user);
    expect(await screen.findByTestId('fork-error')).toHaveTextContent('You cannot create in the chosen project');
    expect(screen.queryByTestId('fork-complete-dialog')).not.toBeInTheDocument();
    expect(onError).toHaveBeenCalledTimes(1);
  });
});
