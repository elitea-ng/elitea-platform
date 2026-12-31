import type { ReactElement } from 'react';

import { configure, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { PageChromeProvider, useShellCrumbs } from '@/shared/ui/page-chrome';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { EditToolkit } from './EditToolkit';
import { renderToolkitsRoute } from './__tests__/testRouter';
import { toolkitReads } from './__tests__/toolkitReads';
import { useDeletedNotice } from './lib/toolkitDeletedNotice';

// Delete on the toolkit / MCP detail page (issue 3958): the page whose
// subject was deleted must not stay open with Save enabled. It goes back to
// the list, which says the delete worked; a refused delete stays and says why.

installCodeMirrorTestPolyfills();
configure({ asyncUtilTimeout: testTimeout(5_000) });
vi.setConfig({ testTimeout: testTimeout(30_000) });

const DELETE_PATH = '/api/v2/elitea_core/tool/prompt_lib/:projectId/:toolkitId';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    ...toolkitReads(() =>
      HttpResponse.json({
        rows: [{ id: '00000041-0000-4000-8001-000000000000', type: 'mcp', name: 'Ctx7', description: '', settings: { url: 'https://example.test/mcp' }, meta: {}, created_at: '2026-01-01T00:00:00Z', author_id: '00000001-0000-4000-8001-000000000000' }],
        total: 1,
      }),
    ),
    http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({})),
    getPermissionListMockHandler([
      { name: PERMISSIONS.applications.delete, enabled: true },
      { name: PERMISSIONS.toolkits.delete, enabled: true },
    ]),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

/** The page names itself in the shell's title row: the probe shows it, so a test can wait for the toolkit to load. */
function CrumbProbe(): ReactElement {
  return <div data-testid="crumbs">{useShellCrumbs().map((crumb) => crumb.label).join(' / ')}</div>;
}

function page(isMCP = true): ReactElement {
  return (
    <PageChromeProvider>
      <EditToolkit isMCP={isMCP} />
      <CrumbProbe />
    </PageChromeProvider>
  );
}

/** What the list will say when it mounts: the message the page left for it. */
function NoticeProbe(): ReactElement {
  return <div data-testid="notice-probe">{useDeletedNotice().message ?? ''}</div>;
}

async function confirmDelete(): Promise<void> {
  const user = userEvent.setup();
  // Delete is a row of the More actions menu (#4978); it asks for the name before it deletes.
  await user.click(await screen.findByRole('button', { name: 'More actions' }));
  const row = await screen.findByRole('menuitem', { name: 'Delete' });
  await waitFor(() => expect(row).not.toHaveAttribute('aria-disabled', 'true'));
  await user.click(row);
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText('Name'), 'Ctx7');
  await user.click(within(dialog).getByRole('button', { name: 'Delete' }));
}

describe('EditToolkit delete', () => {
  it('goes back to the MCPs list with a "deleted" message once the MCP is deleted', async () => {
    let deleted: string | undefined;
    server.use(
      http.delete(DELETE_PATH, ({ params }) => {
        deleted = String(params['toolkitId']);
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const { router } = renderToolkitsRoute(
      page(),
      '/toolkits/all/00000041-0000-4000-8001-000000000000',
      { projectId: '00000001-0000-4000-8001-000000000000', instantTransitions: true },
    );
    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('Ctx7'));
    await confirmDelete();

    await waitFor(() => expect(deleted).toBe('00000041-0000-4000-8001-000000000000'));
    expect(await screen.findByTestId('mcps-list-route')).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/mcps/all');
    render(<NoticeProbe />);
    expect(screen.getByTestId('notice-probe')).toHaveTextContent('The MCP "Ctx7" has been deleted.');
  });

  it('stays on the page and says why when the delete is refused', async () => {
    server.use(http.delete(DELETE_PATH, () => HttpResponse.json({ error: 'toolkit is in use' }, { status: 409 })));
    const { router } = renderToolkitsRoute(
      page(),
      '/toolkits/all/00000041-0000-4000-8001-000000000000',
      { projectId: '00000001-0000-4000-8001-000000000000', instantTransitions: true },
    );
    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('Ctx7'));
    await confirmDelete();

    expect(await screen.findByTestId('toolkit-delete-error')).toHaveTextContent('toolkit is in use');
    expect(router.state.location.pathname).toBe('/toolkits/all/00000041-0000-4000-8001-000000000000');
  });

  it('says the toolkit could not be deleted when the request fails without a reason', async () => {
    server.use(http.delete(DELETE_PATH, () => HttpResponse.error()));
    const { router } = renderToolkitsRoute(page(false), '/toolkits/all/00000041-0000-4000-8001-000000000000', { projectId: '00000001-0000-4000-8001-000000000000', instantTransitions: true });
    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('Ctx7'));
    await confirmDelete();

    expect(await screen.findByTestId('toolkit-delete-error')).toHaveTextContent('The toolkit could not be deleted.');
    expect(router.state.location.pathname).toBe('/toolkits/all/00000041-0000-4000-8001-000000000000');
  });
});
