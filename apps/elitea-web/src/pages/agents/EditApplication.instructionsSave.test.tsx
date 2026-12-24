/**
 * Issue 3752 - an instructions-only edit enables Save on a version the Builder patched.
 * The version is read through the URL's version id, with the Builder's backup version in the list,
 * and the stored text in the shapes a Builder write can leave (CRLF, trailing newline, absent).
 *
 * The cause: Save reads RHF's `formState.isValid`, and RHF computes it only while something has
 * read it. The Save bar, its only reader, mounts after the first load, and the form values reset
 * before that (when the agent arrives, or on a refetch) left `isValid` false. Instructions live
 * outside the form, so editing them never re-validated it; a Description edit did.
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent, { type UserEvent } from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { getGetApplicationMockHandler, getGetApplicationVersionDetailMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { ApplicationDetail, ApplicationVersionDetail } from '@/shared/api/generated/model';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { EditApplication } from './EditApplication';
import { EDITOR_GRANT_NAMES, editorGrants } from './__tests__/editorGrants';
import { renderAgentsRoute } from './__tests__/testRouter';

installCodeMirrorTestPolyfills();

function patched(instructions: string | undefined): ApplicationVersionDetail {
  return {
    id: '00000002-0000-4000-8001-000000000000',
    application_id: '00000042-0000-4000-8001-000000000000',
    name: 'mod-v2',
    status: 'draft',
    agent_type: 'classic',
    instructions,
    conversation_starters: [],
    meta: { internal_tools: ['internal_mcp', 'planner'], step_limit: 25 },
  };
}

const DETAIL: ApplicationDetail = {
  id: '00000042-0000-4000-8001-000000000000',
  name: 'Builder Agent',
  description: 'Edited by the Builder',
  icon: '',
  owner_id: '00000009-0000-4000-8001-000000000000',
  created_at: '2026-01-01T00:00:00Z',
  versions: [
    { id: '1', name: 'base', status: 'draft', agent_type: 'classic', created_at: '2026-01-01T00:00:00Z' },
    { id: '00000002-0000-4000-8001-000000000000', name: 'mod-v2', status: 'draft', agent_type: 'classic', created_at: '2026-01-02T00:00:00Z' },
    { id: '3', name: 'mcp-backup-2-20261214', status: 'draft', agent_type: 'classic', created_at: '2026-01-03T00:00:00Z' },
  ],
  version_details: { ...patched('base text'), id: '1', name: 'base' },
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    editorGrants(),
    getGetApplicationMockHandler(DETAIL),
    http.get('*/configurations/models/:projectId', () =>
      HttpResponse.json({
        items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: '00000009-0000-4000-8001-000000000000', default: true }],
        default_model_name: 'gpt-4o',
      }),
    ),
    http.get('*/social/author*', () => HttpResponse.json({ id: '6', name: 'Driver', avatar: '' })),
    http.get('*/configurations/available/', () => HttpResponse.json([])),
    http.get('*/configurations/configurations/:projectId', () =>
      HttpResponse.json({ items: [], total: 0, shared: { items: [], total: 0 } }),
    ),
    http.get('*/configurations/tts_voices/:projectId', () => HttpResponse.json({ voices: [] })),
  );
});

afterEach(() => resetGeneratedClient());

async function editInstructionsOnly(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole('button', { name: 'Edit mode' }));
  const content = document.querySelector('.cm-content');
  if (!(content instanceof HTMLElement)) throw new Error('the Instructions editor is not rendered');
  await user.click(content);
  await user.keyboard('{Control>}a{/Control}New line');
}

const nameLoaded = () => expect(screen.getByTestId('agent-name-input')).toHaveValue('Builder Agent');

describe('EditApplication - instructions-only edit (issue 3752)', () => {
  it.each([
    ['a Builder-patched version', 'You are helpful.\nRef: MOD-2'],
    ['crlf', 'You are helpful.\r\nRef: MOD-2'],
    ['trailing newline', 'You are helpful.\nRef: MOD-2\n'],
    ['var', 'You are {{ helpful }}.\nRef: MOD-2'],
    ['absent', undefined],
  ])('enables Save after an instructions-only edit on %s', async (_label, text) => {
    server.use(getGetApplicationVersionDetailMockHandler(patched(text)));
    const path = '/agents/all/00000042-0000-4000-8001-000000000000/00000002-0000-4000-8001-000000000000';
    renderAgentsRoute(<EditApplication />, path, { projectId: '00000009-0000-4000-8001-000000000000' });
    const user = userEvent.setup({ delay: null });

    await waitFor(nameLoaded, { timeout: testTimeout(5_000) });
    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeDisabled());
    await editInstructionsOnly(user);

    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeEnabled(), { timeout: testTimeout(5_000) });
  }, testTimeout(30_000));

  it('enables Save after a refetch hands the version back as a new object, then an instructions-only edit', async () => {
    server.use(getGetApplicationVersionDetailMockHandler(patched('You are helpful.\nRef: MOD-2')));
    const { queryClient } = renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000/00000002-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const user = userEvent.setup({ delay: null });
    await waitFor(nameLoaded, { timeout: testTimeout(5_000) });
    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeDisabled());

    // The Builder's patch, as a reload or a window-focus refetch brings it back. It differs in a field the form does
    // not show, so structural sharing cannot hand the page the old object.
    server.use(getGetApplicationVersionDetailMockHandler({ ...patched('You are helpful.\nRef: MOD-2'), created_at: '2026-12-15T00:00:00Z' }));
    await queryClient.refetchQueries();
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await editInstructionsOnly(user);

    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeEnabled(), { timeout: testTimeout(5_000) });
  }, testTimeout(30_000));

  it('enables Save after an instructions-only edit when the rights arrive after the agent', async () => {
    let releaseGrants: () => void = () => undefined;
    const grantsHeld = new Promise<void>((resolve) => {
      releaseGrants = resolve;
    });
    server.use(
      getGetApplicationVersionDetailMockHandler(patched('You are helpful.\nRef: MOD-2')),
      getPermissionListMockHandler(async () => {
        await grantsHeld;
        return EDITOR_GRANT_NAMES.map((name) => ({ name, enabled: true }));
      }),
    );
    renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000/00000002-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const user = userEvent.setup({ delay: null });
    await waitFor(nameLoaded, { timeout: testTimeout(5_000) });

    releaseGrants();
    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeDisabled(), { timeout: testTimeout(5_000) });
    await editInstructionsOnly(user);

    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeEnabled(), { timeout: testTimeout(5_000) });
  }, testTimeout(30_000));
});
