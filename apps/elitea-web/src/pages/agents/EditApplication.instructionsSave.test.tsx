/**
 * Issue 3752 - an instructions-only edit enables Save on a version the Builder patched.
 * The version is read through the URL's version id, with the Builder's backup version in the list,
 * and the stored text in the shapes a Builder write can leave (CRLF, trailing newline, absent).
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetApplicationMockHandler, getGetApplicationVersionDetailMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { ApplicationDetail, ApplicationVersionDetail } from '@/shared/api/generated/model';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { EditApplication } from './EditApplication';
import { editorGrants } from './__tests__/editorGrants';
import { renderAgentsRoute } from './__tests__/testRouter';

installCodeMirrorTestPolyfills();

function patched(instructions: string | undefined): ApplicationVersionDetail {
  return {
    id: '2',
    application_id: '42',
    name: 'mod-v2',
    status: 'draft',
    agent_type: 'classic',
    instructions,
    conversation_starters: [],
    meta: { internal_tools: ['internal_mcp', 'planner'], step_limit: 25 },
  };
}

const DETAIL: ApplicationDetail = {
  id: '42',
  name: 'Builder Agent',
  description: 'Edited by the Builder',
  icon: '',
  owner_id: '9',
  created_at: '2026-01-01T00:00:00Z',
  versions: [
    { id: '1', name: 'base', status: 'draft', agent_type: 'classic', created_at: '2026-01-01T00:00:00Z' },
    { id: '2', name: 'mod-v2', status: 'draft', agent_type: 'classic', created_at: '2026-01-02T00:00:00Z' },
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
        items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: '9', default: true }],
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

describe('EditApplication - instructions-only edit (issue 3752)', () => {
  it.each([
    ['a Builder-patched version', 'You are helpful.\nRef: MOD-2'],
    ['crlf', 'You are helpful.\r\nRef: MOD-2'],
    ['trailing newline', 'You are helpful.\nRef: MOD-2\n'],
    ['var', 'You are {{ helpful }}.\nRef: MOD-2'],
    ['absent', undefined],
  ])('enables Save after an instructions-only edit on %s', async (_label, text) => {
    server.use(getGetApplicationVersionDetailMockHandler(patched(text)));
    const path = '/agents/all/42/2';
    renderAgentsRoute(<EditApplication />, path, { projectId: '9' });
    const user = userEvent.setup({ delay: null });

    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('Builder Agent'), { timeout: testTimeout(5_000) });
    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeDisabled());
    await user.click(screen.getByRole('button', { name: 'Edit mode' }));
    const content = document.querySelector('.cm-content');
    if (!(content instanceof HTMLElement)) throw new Error('the Instructions editor is not rendered');
    await user.click(content);
    await user.keyboard('{Control>}a{/Control}New line');

    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeEnabled(), { timeout: testTimeout(5_000) });
  }, testTimeout(30_000));
});
