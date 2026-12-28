/**
 * Issue 3423 — typing "/" in a saved agent's Instructions lists the attached
 * agents, pipelines and toolkits, and "~" lists its skills. Exercised through
 * the REAL agent editor route: the page has to hand the field the version, its
 * tools and the project, which it did not.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetApplicationMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getListApplicationSkillsMockHandler } from '@/shared/api/generated/skills/skills.msw';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';

import { EditApplication } from './EditApplication';
import { editorGrants } from './__tests__/editorGrants';
import { renderAgentsRoute } from './__tests__/testRouter';
import { testTimeout } from '@/test/timeouts';

installCodeMirrorTestPolyfills();

const DETAIL = {
  id: '00000042-0000-4000-8001-000000000000',
  name: 'Orchestrator',
  description: 'Delegates work',
  icon: '',
  owner_id: '9',
  created_at: '2026-01-01T00:00:00Z',
  versions: [{ id: '1', name: 'base', status: 'draft', agent_type: 'classic', created_at: '2026-01-01T00:00:00Z' }],
  version_details: {
    id: '1',
    application_id: '00000042-0000-4000-8001-000000000000',
    name: 'base',
    status: 'draft',
    instructions: '',
    conversation_starters: [],
    tools: [
      { id: '00000005-0000-4000-8001-000000000000', tool_id: '00000005-0000-4000-8001-000000000000', type: 'application', name: 'Planner agent', config: { application_id: '00000003-0000-4000-8001-000000000000', application_version_id: '00000004-0000-4000-8001-000000000000' } },
      { id: '00000006-0000-4000-8001-000000000000', tool_id: '00000006-0000-4000-8001-000000000000', type: 'application', name: 'Summarizer pipeline', config: { application_id: '00000007-0000-4000-8001-000000000000', application_version_id: '00000008-0000-4000-8001-000000000000' } },
      { id: '00000009-0000-4000-8001-000000000000', tool_id: '00000009-0000-4000-8001-000000000000', type: 'github', name: 'Github', selected_tools: ['create_issue'] },
    ],
  },
};

/**
 * The Instructions editor: CodeMirror's `.cm-content` is the element a person types into.
 * A saved agent opens its Instructions in Preview (issue 3577), so this switches to Edit first.
 */
async function instructionsEditor(user: ReturnType<typeof userEvent.setup>): Promise<HTMLElement> {
  await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('Orchestrator'), { timeout: testTimeout(15_000) });
  await user.click(screen.getByRole('button', { name: 'Edit mode' }));
  const content = document.querySelector('.cm-content');
  if (!(content instanceof HTMLElement)) throw new Error('the Instructions editor is not rendered');
  return content;
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    // The owner's write rights: the editor is read-only without them (issue 3509).
    editorGrants(),
    getGetApplicationMockHandler(DETAIL),
    http.get('*/configurations/models/:projectId', () =>
      HttpResponse.json({
        items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: '00000009-0000-4000-8001-000000000000', default: true }],
        default_model_name: 'gpt-4o',
      }),
    ),
    http.get('*/social/author*', () => HttpResponse.json({ id: '00000006-0000-4000-8001-000000000000', name: 'Driver', avatar: '' })),
  );
});

afterEach(() => resetGeneratedClient());

describe('EditApplication — Instructions mentions (issue 3423)', () => {
  it('lists the attached agent, pipeline and toolkit on "/"', async () => {
    renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const user = userEvent.setup({ delay: null });

    await user.click(await instructionsEditor(user));
    await user.keyboard('/');

    // The tool cards show the same names, so the assertions are scoped to the mention list.
    const list = (await screen.findByText('Mention toolkit, mcp, agent or pipeline')).closest('div')?.parentElement;
    if (!(list instanceof HTMLElement)) throw new Error('the "/" mention list is not rendered');
    expect(within(list).getByText('Planner agent')).toBeInTheDocument();
    expect(within(list).getByText('Summarizer pipeline')).toBeInTheDocument();
    expect(within(list).getByText('Github')).toBeInTheDocument();
  }, testTimeout(20_000));

  it('lists the version\'s skills on "~"', async () => {
    server.use(
      getListApplicationSkillsMockHandler({
        items: [
          {
            id: 'skill-1',
            project_id: '00000009-0000-4000-8001-000000000000',
            name: 'Summarizer skill',
            description: 'Summarizes text',
            type: 'skill',
            is_default: false,
            created_at: '2026-01-01T00:00:00Z',
            updated_at: '2026-01-01T00:00:00Z',
          },
        ],
        total: 1,
        page: 1,
        page_size: 20,
        total_pages: 1,
      }),
    );
    renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const user = userEvent.setup({ delay: null });

    await user.click(await instructionsEditor(user));
    await user.keyboard('~');

    // The header sits in its own box; the list's container is the one above it.
    const list = (await screen.findByText('Mention skill')).closest('div')?.parentElement;
    if (!(list instanceof HTMLElement)) throw new Error('the skill mention list is not rendered');
    // Without the version and the project the list has nothing to read and says "No skills".
    expect(await within(list).findByText('Summarizer skill', {}, { timeout: testTimeout(5_000) })).toBeInTheDocument();
  }, testTimeout(20_000));

  // Issue 3577: a saved agent opens its Instructions in Preview, with the
  // stored text rendered and no editor until Edit mode is chosen.
  it('opens a saved agent\'s Instructions in Preview (issue 3577)', async () => {
    renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const user = userEvent.setup({ delay: null });

    const preview = await screen.findByTestId('agent-instructions-preview', {}, { timeout: testTimeout(5_000) });
    expect(preview).toHaveTextContent('No instructions yet.');
    expect(document.querySelector('.cm-content')).toBeNull();
    expect(screen.queryByTestId('agent-instructions-fullscreen-button')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Edit mode' }));
    await waitFor(() => expect(document.querySelector('.cm-content')).not.toBeNull());
    expect(screen.getByTestId('agent-instructions-fullscreen-button')).toBeInTheDocument();
  }, testTimeout(20_000));
});
