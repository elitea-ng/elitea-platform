/**
 * Settings › General — who may edit the project identity (#6789).
 *
 * The name and icon writes are the project admin's: the server gates them on
 * `models.project_settings.edit`. An editor of a TEAM project holds only
 * `models.project_context.edit` and must see the header read-only. In the
 * caller's PERSONAL project the server accepts `models.project_context.edit`,
 * so the owner (often an `editor` there) keeps the edit control.
 *
 * The page reads the permission set from the network, so the only double is
 * MSW at that boundary.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { server } from '@/test/setup';

import { ProjectGeneral } from './ProjectGeneral';

const BASE = '/api/v2';
const EDIT_LABEL = 'Edit the project icon';

/** Serves the permission set and reports when it has been served. */
function grant(permissions: readonly string[]): () => boolean {
  let served = false;
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () => {
      served = true;
      return HttpResponse.json(permissions.map((name) => ({ name, enabled: true })));
    }),
  );
  return () => served;
}

function mount(projectName: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderWithTheme(
    <QueryClientProvider client={client}>
      <ProjectGeneral projectId={'00000007-0000-4000-8001-000000000000'} projectName={projectName} />
    </QueryClientProvider>,
  );
}

/**
 * The read-only answer is an ABSENT control, which is also what the page shows
 * before the permission set arrives. Wait for the set, let React commit, then
 * read, so the absence is the decision and not the loading state.
 */
async function editControlAfterLoad(served: () => boolean): Promise<HTMLElement | null> {
  await waitFor(() => expect(served()).toBe(true));
  await new Promise((resolve) => setTimeout(resolve, 100));
  return screen.queryByRole('button', { name: EDIT_LABEL });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/project_info/prompt_lib/:projectId/project-info`, () =>
      HttpResponse.json({ name: 'Demo', icon_meta: null, teammates_count: 3 }),
    ),
    // The Auto-discovery section's read (ProjectGeneral.chatDiscovery.test.tsx covers it).
    http.get(`${BASE}/elitea_core/project_chat_discovery/prompt_lib/:projectId`, () =>
      HttpResponse.json({ project_id: '00000007-0000-4000-8001-000000000000', enabled: true }),
    ),
    // The Send to cloud section's read (ProjectGeneral.cloudExecutor.test.tsx covers it).
    http.get(`${BASE}/elitea_core/project_cloud_executor/prompt_lib/:projectId`, () =>
      HttpResponse.json({
        project_id: '00000007-0000-4000-8001-000000000000', platform_enabled: false, project_default_enabled: false,
        explicit: null, source: 'default', enabled: false,
      }),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Settings › General — project identity edit gate', () => {
  it('lets the team project admin edit the identity', async () => {
    grant(['models.project_settings.edit', 'models.project_context.edit']);
    mount('Team Alpha');
    expect(await screen.findByRole('button', { name: EDIT_LABEL })).toBeInTheDocument();
  });

  it('shows a team project editor the identity read-only', async () => {
    const served = grant(['models.project_context.edit']);
    mount('Team Alpha');
    expect(await editControlAfterLoad(served)).toBeNull();
  });

  it('lets the owner of a personal project edit its identity as an editor', async () => {
    grant(['models.project_context.edit']);
    mount('project_user_00000042-0000-4000-8001-000000000000');
    expect(await screen.findByRole('button', { name: EDIT_LABEL })).toBeInTheDocument();
  });

  it('shows a viewer the identity read-only, even in a personal project', async () => {
    const served = grant(['models.project_context.view']);
    mount('project_user_00000042-0000-4000-8001-000000000000');
    expect(await editControlAfterLoad(served)).toBeNull();
  });
});

// #3716: the page has a Default Modules section after Connection; Agent & Pipeline Builder is one of its rows,
// as in v1, not a section of its own.
describe('Settings › General — Default Modules section (#3716)', () => {
  it('renders Default Modules in place of the Agent & Pipeline Builder section', async () => {
    grant(['models.project_context.edit']);
    mount('Team Alpha');
    expect(await screen.findByTestId('default-modules-section')).toBeInTheDocument();
    expect(screen.getByText('Default Modules')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-pipeline-builder-section')).toBeNull();
    const sections = [...document.querySelectorAll('[data-testid$="-section"]')]
      .map((node) => node.getAttribute('data-testid'));
    expect(sections.indexOf('default-modules-section')).toBe(sections.indexOf('connection-section') + 1);
  });
});

// The connection details and call samples live ONLY here (anchor `connection`); AI Providers links to it.
describe('Settings › General — Connection section', () => {
  afterEach(() => window.history.replaceState(null, '', '/'));

  it('is open on arrival and holds the connection panel with the project id', async () => {
    grant(['models.project_context.edit']);
    mount('Team Alpha');
    const panel = await screen.findByTestId('project-connection-panel');
    expect(panel).toHaveAttribute('id', 'connection');
    expect(panel).toHaveTextContent('00000007-0000-4000-8001-000000000000');
  });

  it('scrolls to the connection block when the address says #connection, and not otherwise', async () => {
    const scroll = vi.fn();
    window.HTMLElement.prototype.scrollIntoView = scroll;
    grant(['models.project_context.edit']);
    mount('Team Alpha');
    await screen.findByTestId('project-connection-panel');
    expect(scroll).not.toHaveBeenCalled();
    window.history.replaceState(null, '', '/#connection');
    mount('Team Alpha');
    await waitFor(() => expect(scroll).toHaveBeenCalled());
    expect(scroll.mock.contexts.at(-1)).toHaveAttribute('id', 'connection');
  });
});
