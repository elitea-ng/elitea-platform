import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import { getListApplicationsMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';
import { SidePanelHarness } from '@/test/sidePanelHarness';

import { Applications } from './Applications';
import { renderAgentsRoute } from './__tests__/testRouter';

// The "Forked from" link of a fork in the table (#4972): it opens the source where it lives, and a click on a
// source that cannot be opened ends in words with the reason, never in an error page.

const globals = globalThis as unknown as Record<string, unknown>;
const PUBLIC = '00000001-0000-4000-8001-000000000000';
const MINE = '00000009-0000-4000-8001-000000000000';
const OTHER = '0000000a-0000-4000-8001-000000000000';
const SOURCE = '0000000b-0000-4000-8001-000000000000';
const FORK = '0000000c-0000-4000-8001-000000000000';

function forkRow() {
  return {
    id: FORK,
    name: 'My fork',
    status: 'draft',
    description: '',
    tags: [],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    owner_id: 'user-1',
    is_forked: true,
    meta: { parent_entity_id: SOURCE, parent_project_id: OTHER },
    has_interrupt: false,
  };
}

beforeEach(() => {
  globals['elitea_ui_config'] = { vite_server_url: 'https://elitea.example', vite_base_uri: '/', vite_public_project_id: PUBLIC };
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    getListApplicationsMockHandler({ rows: [forkRow()], total: 1, page: 1, page_size: 20, total_pages: 1, facets: { statuses: { draft: 1 }, origins: { forked: 1 } } }),
    getPermissionListMockHandler([{ name: 'models.applications.applications.create', enabled: true }]),
    http.get('*/projects/project/default', () => HttpResponse.json([{ id: OTHER, name: 'Other', suspended: false }, { id: MINE, name: 'Mine', suspended: false }])),
  );
});

afterEach(() => {
  window.history.replaceState(null, '', '/');
  resetGeneratedClient();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
});

async function openTableLink() {
  // The list reads the view from the address of the window, not from the test router.
  window.history.replaceState(null, '', '/?view=table');
  const user = userEvent.setup();
  const view = renderAgentsRoute(<SidePanelHarness><Applications /></SidePanelHarness>, '/agents/all?view=table', { projectId: MINE });
  return { user, link: await screen.findByTestId('entity-row-forked-from'), ...view };
}

function openTableLinkOff(): void {
  window.history.replaceState(null, '', '/?view=table');
  renderAgentsRoute(<SidePanelHarness><Applications /></SidePanelHarness>, '/agents/all?view=table', { projectId: MINE });
}

describe('the Forked from link of a fork in the table (#4972)', () => {
  it('opens the source agent', async () => {
    let requests = 0;
    let release: () => void = () => undefined;
    const gate = new Promise<void>((resolve) => { release = resolve; });
    server.use(
      http.get(`*/elitea_core/application/prompt_lib/${OTHER}/${SOURCE}`, async () => {
        requests += 1;
        await gate;
        return HttpResponse.json({ id: SOURCE, name: 'Source', versions: [] });
      }),
    );
    const { user, link, router } = await openTableLink();
    // Two clicks while the check is still running: the row says it is busy, and the second click does nothing.
    await user.dblClick(link);
    await waitFor(() => expect(link).toHaveAttribute('aria-busy', 'true'));
    release();
    await waitFor(() => expect(router.state.location.pathname).toBe(`/agents/all/${SOURCE}`));
    expect(requests).toBe(1);
  });

  it('shows words with the reason, and no link, when the source was deleted', async () => {
    server.use(http.get(`*/elitea_core/application/prompt_lib/${OTHER}/${SOURCE}`, () => HttpResponse.json({ error: 'not found' }, { status: 404 })));
    const { user, link, router } = await openTableLink();
    await user.click(link);
    expect(await screen.findByTestId('entity-row-forked-from-unavailable')).toBeInTheDocument();
    expect(screen.queryByTestId('entity-row-forked-from')).toBeNull();
    expect(router.state.location.pathname).not.toContain(SOURCE);
  });

  it('stays on the list when the check fails for another reason', async () => {
    server.use(http.get(`*/elitea_core/application/prompt_lib/${OTHER}/${SOURCE}`, () => HttpResponse.json({ error: 'boom' }, { status: 500 })));
    const { user, link, router } = await openTableLink();
    await user.click(link);
    await waitFor(() => expect(link).not.toHaveAttribute('aria-busy', 'true'));
    expect(router.state.location.pathname).toBe('/agents/all');
    expect(screen.getByTestId('entity-row-forked-from')).toBeInTheDocument();
  });

  it('shows words from the start when the person is not a member of the project of the source', async () => {
    server.use(http.get('*/projects/project/default', () => HttpResponse.json([{ id: MINE, name: 'Mine', suspended: false }])));
    openTableLinkOff();
    expect(await screen.findByTestId('entity-row-forked-from-unavailable')).toBeInTheDocument();
    expect(screen.queryByTestId('entity-row-forked-from')).toBeNull();
  });
});
