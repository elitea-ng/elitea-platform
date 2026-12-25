/**
 * The pipeline editor's `⋮` menu: Export and Delete.
 *
 * Both used to be absent — this file's subject (`EditPipelineActions.tsx`)
 * stated that "export and delete have no pipeline-side mount point yet", and
 * the legacy suite's `test_delete_pipeline_via_ui_menu` and
 * `test_export_pipeline_if_available` had no control to drive.
 *
 * Each test asserts the REQUEST that reached the server, or the download the
 * browser was asked to make, never that a menu item exists: a menu item wired
 * to nothing looks exactly like one that works, which is the failure class
 * this app has produced before.
 */
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { ApplicationDetail, ApplicationVersionDetail } from '@/shared/api/generated/model';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';
import { exportNotFound, exportOk } from '@/test/msw/handlers/download';

import { renderPipelinesRoute } from '../__tests__/testRouter';
import { EditPipelineActions } from './EditPipelineActions';

const globals = globalThis as unknown as Record<string, unknown>;
const BASE = '/api/v2';
const PROJECT = 'proj-1';

function setConfig(): void {
  globals['elitea_ui_config'] = {
    vite_server_url: 'https://elitea.example',
    vite_base_uri: '/',
    vite_public_project_id: '00000001-0000-4000-8001-000000000000',
  };
  resetConfigForTests();
}

const detail = { id: '00000007-0000-4000-8001-000000000000', name: 'Audit Pipeline' } as unknown as ApplicationDetail;
const activeVersion = { id: '11', status: 'draft' } as unknown as ApplicationVersionDetail;

/** The owner's delete and fork rights; the generated default answers random names, which grant nothing. */
function grant(names: readonly string[]): void {
  server.use(getPermissionListMockHandler(names.map((name) => ({ name, enabled: true }))));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  setConfig();
  grant(['models.applications.application.delete', 'models.applications.fork.post']);
});

afterEach(() => {
  resetGeneratedClient();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  vi.restoreAllMocks();
});

function renderActions() {
  return renderPipelinesRoute(
    <EditPipelineActions
      applicationId={'00000007-0000-4000-8001-000000000000'}
      detail={detail}
      activeVersion={activeVersion}
      projectId={PROJECT}
      tab="all"
    />,
    '/pipelines/all/00000007-0000-4000-8001-000000000000',
    { projectId: PROJECT },
  );
}

async function openMenu(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.click(await screen.findByTestId('pipeline-lifecycle-menu-button'));
}

describe('EditPipelineActions — export', () => {
  it('downloads the pipeline as markdown, following the open version', async () => {
    const captured: { url: string; authorization: string | null }[] = [];
    server.use(exportOk('Audit Pipeline.md', captured));
    vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:mock-url');
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => undefined);
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);

    const user = userEvent.setup();
    renderActions();
    await openMenu(user);
    await user.click(screen.getByTestId('pipeline-export-menuitem'));

    await waitFor(() => expect(clickSpy).toHaveBeenCalledTimes(1));
    // The markdown branch and the open version are both part of the contract:
    // a request without `format=md` would save a JSON body under a `.md` name.
    expect(captured[0]?.url).toContain('format=md');
    expect(captured[0]?.url).toContain('11');
  });

  it('reports a refused export instead of failing silently', async () => {
    server.use(exportNotFound());
    const user = userEvent.setup();
    renderActions();
    await openMenu(user);
    await user.click(screen.getByTestId('pipeline-export-menuitem'));

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to export this pipeline.');
  });
});

describe('EditPipelineActions — delete', () => {
  it('asks for the name before it deletes anything', async () => {
    let deleted = 0;
    server.use(
      http.delete(`${BASE}/elitea_core/application/prompt_lib/:projectId/:applicationId`, () => {
        deleted += 1;
        return HttpResponse.json({ ok: true });
      }),
    );
    const user = userEvent.setup();
    renderActions();
    await openMenu(user);
    await user.click(await screen.findByTestId('pipeline-delete-menuitem'));

    expect(await screen.findByText('Delete pipeline')).toBeInTheDocument();
    const confirm = screen.getByRole('button', { name: /confirm|delete/i });
    expect(confirm).toBeDisabled();
    expect(deleted).toBe(0);
  });

  it('deletes the pipeline once the name is typed, and leaves the editor', async () => {
    const seen: string[] = [];
    server.use(
      http.delete(`${BASE}/elitea_core/application/prompt_lib/:projectId/:applicationId`, ({ request }) => {
        seen.push(request.url);
        return HttpResponse.json({ ok: true });
      }),
    );
    const user = userEvent.setup();
    const { router } = renderActions();
    await openMenu(user);
    await user.click(await screen.findByTestId('pipeline-delete-menuitem'));

    await user.type(await screen.findByRole('textbox'), 'Audit Pipeline');
    await user.click(screen.getByRole('button', { name: /confirm|delete/i }));

    await waitFor(() => expect(seen).toHaveLength(1));
    expect(seen[0]).toContain(`/${PROJECT}/00000007-0000-4000-8001-000000000000`);
    // The list tab the editor was opened from — a delete that stayed on the
    // editor of a pipeline that no longer exists is the defect this asserts on.
    await waitFor(() => expect(router.state.location.pathname).toBe('/pipelines/all'));
  });

  it('reports a refused delete and keeps the reader on the page', async () => {
    server.use(
      http.delete(`${BASE}/elitea_core/application/prompt_lib/:projectId/:applicationId`, () =>
        HttpResponse.json({ error: 'nope' }, { status: 400 }),
      ),
    );
    const user = userEvent.setup();
    const { router } = renderActions();
    await openMenu(user);
    await user.click(await screen.findByTestId('pipeline-delete-menuitem'));
    await user.type(await screen.findByRole('textbox'), 'Audit Pipeline');
    await user.click(screen.getByRole('button', { name: /confirm|delete/i }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to delete this pipeline.');
    expect(router.state.location.pathname).toBe('/pipelines/all/00000007-0000-4000-8001-000000000000');
  });
});

// Issue 3509: a Viewer keeps Chat, Export and the menu; Delete is the owner's.
describe('EditPipelineActions — as a Viewer', () => {
  it('offers Export but no Delete and no Fork without those permissions', async () => {
    grant(['models.applications.export_import.export']);
    const user = userEvent.setup();
    renderActions();
    await openMenu(user);

    expect(await screen.findByTestId('pipeline-export-menuitem')).toBeInTheDocument();
    expect(screen.queryByTestId('pipeline-delete-menuitem')).not.toBeInTheDocument();
    expect(screen.queryByTestId('pipeline-fork-menuitem')).not.toBeInTheDocument();
  });
});

describe('EditPipelineActions — run history (#3894)', () => {
  it('opens the Run history page of this pipeline from the menu', async () => {
    grant(['models.applications.application.update', 'models.applications.fork.post']);
    const user = userEvent.setup();
    const { router } = renderActions();
    await openMenu(user);
    await user.click(screen.getByTestId('pipeline-run-history-menuitem'));

    await waitFor(() => expect(router.state.location.pathname).toBe('/pipelines/all/00000007-0000-4000-8001-000000000000/history'));
    // The open version goes along, so closing the page comes back to it.
    expect(router.state.location.search).toMatchObject({ version: '11' });
  });

  it('offers no Run history to a Viewer, as the editor itself offers none', async () => {
    grant(['models.applications.fork.post']);
    const user = userEvent.setup();
    renderActions();
    await openMenu(user);

    expect(screen.queryByTestId('pipeline-run-history-menuitem')).not.toBeInTheDocument();
  });
});
