/**
 * Issue 4110, through the REAL agent editor route: an agent whose still is a
 * drawn default (`default:owl`, what a blueprint import and a hired sub-agent
 * store) saves with that still, and a refused save shows the server's reason
 * with the support reference instead of only "Failed to save your changes.";
 * a refused run cap shows that reason under its field as well.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetApplicationMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { EditApplication } from './EditApplication';
import { editorGrants } from './__tests__/editorGrants';
import { renderAgentsRoute } from './__tests__/testRouter';

installCodeMirrorTestPolyfills();

const DEFAULT_PACK = { schema: 'elitea.avatar_pack/v1' as const, slots: { still: { url: 'default:owl' } } };
const VERSION_PUT = '*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId';

function importedAgent() {
  return {
    id: '00000042-0000-4000-8001-000000000000',
    name: 'Factory Triage',
    description: 'Imported from a blueprint',
    icon: '',
    owner_id: 'user-1',
    created_at: '2026-01-01T00:00:00Z',
    versions: [{ id: '1', name: 'base', status: 'draft', agent_type: 'classic', created_at: '2026-01-01T00:00:00Z' }],
    version_details: {
      id: '1',
      application_id: '00000042-0000-4000-8001-000000000000',
      name: 'base',
      status: 'draft',
      instructions: 'Triage issues.',
      conversation_starters: [],
      avatar_pack: DEFAULT_PACK,
    },
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    getGetApplicationMockHandler(importedAgent()),
    editorGrants(),
    http.get('*/social/author*', () => HttpResponse.json({ id: '6', name: 'Driver', avatar: '' })),
    http.put('*/elitea_core/application/prompt_lib/:projectId/:id', () => HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000' }, { status: 201 })),
  );
});

afterEach(() => resetGeneratedClient());

/** Opens the editor, edits the description and clicks Save. */
async function editAndSave(): Promise<void> {
  renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
  const user = userEvent.setup();
  await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('Factory Triage'), { timeout: testTimeout(15_000) });
  await user.type(screen.getByTestId('agent-description-input'), '!');
  const save = screen.getByTestId('agent-save-button');
  await waitFor(() => expect(save).toBeEnabled());
  await user.click(save);
}

describe('EditApplication — an agent with a drawn default still (issue 4110)', () => {
  it('saves the version with its default still, not a pack with no slot', async () => {
    const bodies: Record<string, unknown>[] = [];
    server.use(
      http.put(VERSION_PUT, async ({ request }) => {
        bodies.push((await request.json()) as Record<string, unknown>);
        return HttpResponse.json({ id: '1', application_id: '00000042-0000-4000-8001-000000000000', name: 'base', status: 'draft' }, { status: 201 });
      }),
    );
    await editAndSave();

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.['avatar_pack']).toEqual(DEFAULT_PACK);
    expect(screen.queryByRole('alert')).toBeNull();
  }, testTimeout(20_000));

  it("shows the server's reason and the support reference when a save is refused", async () => {
    server.use(
      http.put(VERSION_PUT, () =>
        HttpResponse.json(
          { error: 'the avatar pack needs a still', code: 'avatar_pack_invalid' },
          { status: 400, headers: { 'X-Elitea-Support-Ref': 'sr-0123456789abcdef' } },
        ),
      ),
    );
    await editAndSave();

    expect(await screen.findByText('the avatar pack needs a still')).toHaveAttribute('role', 'alert');
    expect(screen.queryByText('Failed to save your changes.')).toBeNull();
    const reference = screen.getByTestId('failure-reference');
    expect(within(reference).getByText(/Support ref: sr-0123456789abcdef/)).toBeInTheDocument();
    expect(within(reference).getByText(/Error code: avatar_pack_invalid/)).toBeInTheDocument();
  }, testTimeout(20_000));

  it('shows a refused run cap in the banner and under its field until the field changes (RUN_CAP_ABOVE_TIER)', async () => {
    const reason = 'meta.run_caps.max_tool_calls is 400, above the platform cap 200 for low tier agents';
    server.use(
      http.put(VERSION_PUT, () =>
        HttpResponse.json(
          { error: reason, code: 'RUN_CAP_ABOVE_TIER', cap: 'max_tool_calls', requested: 400, tier: 'low', tier_cap: 200 },
          { status: 422 },
        ),
      ),
      // The tier's caps are not readable to this person, so the editor has no
      // local ceiling and the server is the one that refuses (as on the demo).
      http.get('*/elitea_core/run_caps/prompt_lib/:projectId/:applicationId', () =>
        HttpResponse.json({ error: 'forbidden' }, { status: 403 }),
      ),
    );
    renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const user = userEvent.setup();
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('Factory Triage'), { timeout: testTimeout(15_000) });
    const field = screen.getByTestId('agent-meta-run-caps-max-tool-calls');
    await user.type(field, '400');
    const save = screen.getByTestId('agent-save-button');
    await waitFor(() => expect(save).toBeEnabled());
    await user.click(save);

    expect(await screen.findByRole('alert')).toHaveTextContent(reason);
    const helper = () => document.getElementById(field.getAttribute('aria-describedby') ?? '');
    expect(helper()).toHaveTextContent(reason);
    expect(field).toHaveAttribute('aria-invalid', 'true');

    await user.clear(field);
    await user.type(field, '150');
    expect(helper()).not.toHaveTextContent(reason);
    expect(field).toHaveAttribute('aria-invalid', 'false');
  }, testTimeout(20_000));
});
