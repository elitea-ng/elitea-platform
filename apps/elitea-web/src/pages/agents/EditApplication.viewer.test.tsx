/**
 * Issue 3509: the agent editor as a project VIEWER sees it.
 *
 * The E2E suite signs in as an administrator, which is how a Viewer came to
 * get the owner's editor (Save As Version, Discard, Edit with AI, Delete, an
 * editable form) without any test noticing. Every test here answers the
 * permission list with the Viewer's subset of the editor's rights: export and
 * fork, no `application.update`, no `application.delete`, no publish.
 */
import { screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getGetApplicationMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { EditApplication } from './EditApplication';
import { VIEWER_EDITOR_GRANTS, editorGrants } from './__tests__/editorGrants';
import { renderAgentsRoute } from './__tests__/testRouter';

// The real editor route, as in EditApplication.test.tsx: the first paint is heavy under coverage.
vi.setConfig({ testTimeout: testTimeout(30_000) });

installCodeMirrorTestPolyfills();

const VERSIONS = [
  { id: '1', name: 'base', status: 'draft', agent_type: 'classic', created_at: '2026-01-01T00:00:00Z' },
  { id: '2', name: 'V1', status: 'draft', agent_type: 'classic', created_at: '2026-01-02T00:00:00Z' },
];

function detail() {
  return {
    id: '00000042-0000-4000-8001-000000000000',
    name: 'QA SDLC Copilot',
    description: 'A helpful agent',
    icon: '',
    owner_id: 'user-1',
    created_at: '2026-01-01T00:00:00Z',
    versions: VERSIONS,
    version_details: {
      id: '1',
      application_id: '00000042-0000-4000-8001-000000000000',
      name: 'base',
      status: 'draft',
      instructions: 'Be helpful.',
      conversation_starters: [],
    },
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    getGetApplicationMockHandler(detail()),
    http.get('*/configurations/models/:projectId', () =>
      HttpResponse.json({
        items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: '00000009-0000-4000-8001-000000000000', default: true }],
        default_model_name: 'gpt-4o',
      }),
    ),
    http.get('*/social/author*', () => HttpResponse.json({ id: '6', name: 'Viewer', avatar: '' })),
    // The editor's AI-edit service prompts and the test chat's voices, served
    // as EditApplication.test.tsx serves them: unserved, each read failed into
    // an error path on every first paint.
    http.get('*/configurations/available/', () => HttpResponse.json([])),
    http.get('*/configurations/configurations/:projectId', () =>
      HttpResponse.json({ items: [], total: 0, shared: { items: [], total: 0 } }),
    ),
    http.get('*/configurations/tts_voices/:projectId', () => HttpResponse.json({ voices: [] })),
  );
});

afterEach(() => resetGeneratedClient());

function openAs(grants: readonly string[]): void {
  server.use(editorGrants(grants));
  renderAgentsRoute(<EditApplication />, '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
}

describe('EditApplication as a Viewer (issue 3509)', () => {
  it('gives a read-only form with no Save, Discard, Save As Version, Edit with AI or Delete', async () => {
    openAs(VIEWER_EDITOR_GRANTS);

    // The row the Viewer keeps: the test chat button and the lifecycle menu.
    expect(await screen.findByTestId('chat-with-agent-button')).toBeInTheDocument();
    expect(screen.getByTestId('agent-lifecycle-menu-button')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toBeDisabled());
    expect(screen.getByTestId('agent-description-input')).toBeDisabled();

    expect(screen.queryByTestId('agent-save-button')).not.toBeInTheDocument();
    expect(screen.queryByTestId('discard-button')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /save as version/i })).not.toBeInTheDocument();
    expect(screen.queryByTestId('agent-instructions-ai-edit-slot')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'delete entity' })).not.toBeInTheDocument();
  });

  it('keeps the version selector, so the Viewer can still switch versions', async () => {
    openAs(VIEWER_EDITOR_GRANTS);

    expect(await screen.findByTestId('version-selector-trigger')).toBeInTheDocument();
    // The test chat stays beside the form: a Viewer may chat with the agent.
    expect(screen.getByTestId('edit-application-test-pane')).toBeInTheDocument();
  });

  it('leaves the owner editor unchanged', async () => {
    openAs([
      'models.applications.application.update',
      'models.applications.application.delete',
      'models.applications.export_import.export',
    ]);

    expect(await screen.findByTestId('agent-save-button')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /save as version/i })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'delete entity' })).toBeInTheDocument();
    expect(screen.getByTestId('agent-name-input')).toBeEnabled();
  });
});
