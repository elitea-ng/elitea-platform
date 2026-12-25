import type { ReactElement, ReactNode } from 'react';

import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getListToolkitInstancesQueryKey } from '@/shared/api/generated/toolkits/toolkits';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PageChromeProvider, useShellCrumbs } from '@/shared/ui/page-chrome';
import { server } from '@/test/setup';

import { CreateToolkit, createdEntityKind } from './CreateToolkit';
import { renderToolkitsRoute } from './__tests__/testRouter';

/** What the shell's title row would show after the section crumb. */
function CrumbProbe(): ReactNode {
  return <div data-testid="crumbs">{useShellCrumbs().map((crumb) => crumb.label).join(' / ')}</div>;
}

function withShell(page: ReactElement): ReactElement {
  return (
    <PageChromeProvider>
      {page}
      <CrumbProbe />
    </PageChromeProvider>
  );
}

/**
 * `ToolkitTypeSelector`'s `CategorySection` rows use `useTextOverflow`
 * (`shared/ui/lib/useTextOverflow.ts`), which constructs a real
 * `ResizeObserver` — jsdom (this project's `node` vitest environment) does
 * not provide one. Same stub `features/toolkits/ui/ToolkitTypeSelector.test.tsx`/
 * `pages/credentials/CredentialTypeSelector.test.tsx` already establish for
 * this exact, pre-existing gap.
 */
class ResizeObserverStub {
  observe(): void {
    // no-op
  }
  disconnect(): void {
    // no-op
  }
}

/** Carries a `type`, so the page mounts the real schema-driven form (and its Toolkit Name field). */
const GITHUB_SCHEMA = { type: 'object', metadata: { label: 'GitHub' }, properties: { selected_tools: { args_schemas: { search_code: { type: 'object' } } } } };

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  vi.stubGlobal('ResizeObserver', ResizeObserverStub);
});

afterEach(() => {
  resetGeneratedClient();
  vi.unstubAllGlobals();
});

describe('CreateToolkit', () => {
  it('shows the type selector first, then the toolkit form once a type is picked', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: 'tk-new', type: 'github', name: 'GitHub' });

    renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });

    expect(await screen.findByText('Choose the toolkit type')).toBeInTheDocument();

    await user.click(await screen.findByText('GitHub'));

    await waitFor(() => expect(screen.queryByText('Choose the toolkit type')).not.toBeInTheDocument());
  });

  /**
   * The E2E locator, at unit level.
   *
   * `e2e/journeys/toolkits/*` and `e2e/fixtures/api.ts:1097` all reach the
   * create page through `getByPlaceholder('Search toolkits')` — the chooser's
   * `CategoryFilter` search box, chosen because a stub route with a bare
   * heading has no form control. That placeholder is therefore a CONTRACT of
   * this page, not an implementation detail of `CategoryFilter`, and nothing
   * below the page level pins it: `ToolkitTypeSelector.test.tsx` addresses the
   * same box by its `aria-label` instead, so the placeholder could be dropped
   * with every unit test still green and five journeys failing at once.
   */
  it('offers the chooser search box the journeys address it by', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));

    renderToolkitsRoute(<CreateToolkit deps={{ createToolkit: vi.fn() }} />, '/toolkits/create', { projectId: 'proj-1' });

    expect(await screen.findByPlaceholderText('Search toolkits')).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'GitHub' })).toBeInTheDocument();
  });

  it('names the page "New MCP" in the shell title row when isMCP is true', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({})));
    const createToolkit = vi.fn();

    renderToolkitsRoute(withShell(<CreateToolkit isMCP deps={{ createToolkit }} />), '/toolkits/create', { projectId: 'proj-1' });

    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('New MCP'));
  });

  it('names the page "New Application" in the shell title row when isApplication is true', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({})));
    const createToolkit = vi.fn();

    renderToolkitsRoute(withShell(<CreateToolkit isApplication deps={{ createToolkit }} />), '/toolkits/create', { projectId: 'proj-1' });

    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('New Application'));
  });

  /**
   * The shell owns the title: the page registers "New Toolkit" as its crumb
   * (the section crumb before it leads back to the list) and draws neither a
   * heading nor a back arrow of its own.
   */
  it('names itself in the shell title row and draws no heading or back arrow', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({})));
    const createToolkit = vi.fn();

    renderToolkitsRoute(withShell(<CreateToolkit deps={{ createToolkit }} />), '/toolkits/create', { projectId: 'proj-1' });

    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('New Toolkit'));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Back' })).toBeNull();
  });

  it('does not render the save/cancel tab bar before a type is picked', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const createToolkit = vi.fn();

    renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });

    await screen.findByText('Choose the toolkit type');
    expect(screen.queryByRole('button', { name: /save/i })).not.toBeInTheDocument();
  });

  it('clicking Save after picking a type calls deps.createToolkit with the real project id and selected type', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: 'tk-new', type: 'github', name: 'GitHub' });

    renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });

    await user.click(await screen.findByText('GitHub'));

    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'My toolkit');
    const saveButton = await screen.findByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    await user.click(saveButton);

    await waitFor(() => expect(createToolkit).toHaveBeenCalledTimes(1));
    expect(createToolkit.mock.calls[0]?.[0]).toMatchObject({ projectId: 'proj-1', type: 'github' });
  });

  // Regression: a successful create used to be silently discarded — no
  // navigation, form still dirty, a second Save duplicated the toolkit.
  it('a successful Save REPLACES the create route with the created toolkit detail route', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: 'tk-new', type: 'github', name: 'GitHub' });

    const { router } = renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });
    const replaceSpy = vi.spyOn(router.history, 'replace');

    await user.click(await screen.findByText('GitHub'));
    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'My toolkit');
    const saveButton = await screen.findByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    await user.click(saveButton);

    await waitFor(() => expect(router.state.location.pathname).toBe('/toolkits/all/tk-new'));
    // History REPLACE, not push — Back must not reopen the stale create form.
    expect(replaceSpy).toHaveBeenCalled();
  });

  // #2144: the list the user returns to must not serve its pre-create page.
  it('a successful Save marks the toolkits list stale so it refetches', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: 'tk-new', type: 'github', name: 'GitHub' });

    const { router, queryClient } = renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries');

    await user.click(await screen.findByText('GitHub'));
    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'My toolkit');
    const saveButton = await screen.findByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    await user.click(saveButton);

    await waitFor(() => expect(router.state.location.pathname).toBe('/toolkits/all/tk-new'));
    expect(invalidate).toHaveBeenCalledWith({ queryKey: getListToolkitInstancesQueryKey('proj-1') });
  });

  // Issue 3684: "Create new" from an agent's + Toolkit menu must come back to
  // that agent with the toolkit to attach (`ToolMenu` reads `newToolkitId`).
  it('a successful Save opened from an agent goes back to its return_url with newToolkitId', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: '00000077-0000-4000-8001-000000000000', type: 'github', name: 'GitHub' });
    const returnUrl = encodeURIComponent('/agents/all/00000005-0000-4000-8001-000000000000?name=Agent&destTab=Configuration');

    const { router } = renderToolkitsRoute(
      <CreateToolkit deps={{ createToolkit }} />,
      `/toolkits/create?source_application_id=5&return_url=${returnUrl}`,
      { projectId: 'proj-1' },
    );

    await user.click(await screen.findByText('GitHub'));
    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'My toolkit');
    const saveButton = await screen.findByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    await user.click(saveButton);

    await waitFor(() => expect(router.state.location.pathname).toBe('/agents/all/00000005-0000-4000-8001-000000000000'));
    expect(router.state.location.search).toMatchObject({ name: 'Agent', destTab: 'Configuration', newToolkitId: '00000077-0000-4000-8001-000000000000' });
  });

  it('ignores a return_url that would leave the app and opens the created toolkit instead (issue 3684)', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: 'tk-new', type: 'github', name: 'GitHub' });

    const { router } = renderToolkitsRoute(
      <CreateToolkit deps={{ createToolkit }} />,
      `/toolkits/create?return_url=${encodeURIComponent('//evil.example/agents')}`,
      { projectId: 'proj-1' },
    );

    await user.click(await screen.findByText('GitHub'));
    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'My toolkit');
    const saveButton = await screen.findByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    await user.click(saveButton);

    await waitFor(() => expect(router.state.location.pathname).toBe('/toolkits/all/tk-new'));
  });

  it('an application create keeps its own destination even with a return_url (issue 3684 review)', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { ...GITHUB_SCHEMA, metadata: { label: 'GitHub', application: true } } })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: '00000012-0000-4000-8001-000000000000', type: 'github', name: 'GitHub' });

    const { router } = renderToolkitsRoute(
      <CreateToolkit
        isApplication
        deps={{ createToolkit }}
      />,
      `/toolkits/create?return_url=${encodeURIComponent('/agents/all/00000005-0000-4000-8001-000000000000')}`,
      { projectId: 'proj-1' },
    );

    await user.click(await screen.findByText('GitHub'));
    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'My toolkit');
    const saveButton = await screen.findByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    await user.click(saveButton);

    await waitFor(() => expect(router.state.location.pathname).toBe('/apps/all/00000012-0000-4000-8001-000000000000'));
  });

  it('a failed Save stays on the create route and shows the error', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockRejectedValue(new Error('boom'));

    const { router } = renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });

    await user.click(await screen.findByText('GitHub'));
    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'My toolkit');
    const saveButton = await screen.findByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    await user.click(saveButton);

    expect(await screen.findByRole('alert')).toHaveTextContent(/failed to create/i);
    expect(router.state.location.pathname).toBe('/toolkits/create');
  });

  // #3779: a blank name is refused on the page and revealed on its field, as v1 does.
  it('does not create a toolkit with an empty name and says the name is required', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: 'tk-new', type: 'github', name: '' });

    const { router } = renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });

    await user.click(await screen.findByText('GitHub'));
    const description = await screen.findByRole('textbox', { name: /description/i });
    await user.type(description, 'x');
    await user.click(await screen.findByRole('button', { name: /save/i }));

    expect(await screen.findByText('Field is required')).toBeInTheDocument();
    expect(createToolkit).not.toHaveBeenCalled();
    expect(router.state.location.pathname).toBe('/toolkits/create');
  });

  // #3777: past the server's limit (128) Save is off; at the old UI limit (32+) it is not.
  it('turns Save off while the name is over 128 characters and accepts 40', async () => {
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: GITHUB_SCHEMA })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: 'tk-new', type: 'github', name: 'x' });

    renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });

    await user.click(await screen.findByText('GitHub'));
    const name = await screen.findByRole('textbox', { name: /toolkit name/i });
    await user.click(name);
    await user.paste('n'.repeat(40));
    const save = await screen.findByRole('button', { name: /save/i });
    await waitFor(() => expect(save).not.toBeDisabled());
    await user.paste('n'.repeat(89));
    await waitFor(() => expect(save).toBeDisabled());
    expect(createToolkit).not.toHaveBeenCalled();
  });

  // A type whose schema requires a credential reference (openapi) is still created without one: only the name and its
  // limits gate Save on this page; the server decides about the rest (the e2e openapi journeys depend on it).
  it('creates an openapi toolkit that has a name but no credential selected', async () => {
    const openapi = {
      type: 'object',
      metadata: { label: 'OpenAPI' },
      properties: { openapi_configuration: { $ref: '#/$defs/OpenApiConfiguration', configuration_types: ['openapi'] }, spec: { type: 'string' } },
      required: ['openapi_configuration', 'spec'],
      $defs: { OpenApiConfiguration: { type: 'object', metadata: { section: 'credentials', type: 'openapi' } } },
    };
    server.use(http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ openapi })));
    const user = userEvent.setup();
    const createToolkit = vi.fn().mockResolvedValue({ id: 'tk-new', type: 'openapi', name: 'x' });

    renderToolkitsRoute(<CreateToolkit deps={{ createToolkit }} />, '/toolkits/create', { projectId: 'proj-1' });

    await user.click(await screen.findByText('OpenAPI'));
    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'my-api');
    const save = await screen.findByRole('button', { name: /^save$/i });
    await waitFor(() => expect(save).not.toBeDisabled());
    await user.click(save);

    await waitFor(() => expect(createToolkit).toHaveBeenCalledTimes(1));
  });
});

/**
 * The destination branch of the baseline's
 * `CreateToolkitToolTabBar.jsx:148-156`: pre-built `mcp_*` types land on the
 * MCP detail route even when created from `/toolkits/create`.
 */
describe('createdEntityKind', () => {
  it('routes MCP creates (and pre-built mcp_* types from the toolkit route) to the MCP page', () => {
    expect(createdEntityKind(true, false, 'mcp')).toBe('mcp');
    expect(createdEntityKind(false, false, 'mcp_github')).toBe('mcp');
  });

  it('the bare "mcp" type means remote MCP, not pre-built — a plain toolkit create keeps its own route', () => {
    expect(createdEntityKind(false, false, 'mcp')).toBe('toolkit');
    expect(createdEntityKind(false, false, 'github')).toBe('toolkit');
  });

  it('application creates land on the apps page', () => {
    expect(createdEntityKind(false, true, 'github')).toBe('app');
  });
});
