import type { ReactElement } from 'react';

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { configure, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import { getGetApplicationMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { PageChromeProvider, useShellCrumbs } from '@/shared/ui/page-chrome';
import { server } from '@/test/setup';
import { NavBlockerDialog, useNavBlockerStore } from '@/widgets/app-shell';

import { EditApplication } from './EditApplication';
import { editorGrants } from './__tests__/editorGrants';
import { renderAgentsRoute } from './__tests__/testRouter';
import { testTimeout } from '@/test/timeouts';

// Under CI's coverage shards this file runs ~5x slower than locally (241 s for
// 36 tests on 2026-11-06, 313 s on 2026-11-11, single tests up to 24 s), and the
// Persona tab (#1604) made the editor heavier. One file-wide ceiling, as AdminApp
// has; no test sets a lower one. Element queries wait up to the file's
// `asyncUtilTimeout` (below), and no query passes a literal `{ timeout }`: a
// literal there replaces that SCALED ceiling with an unscaled one. Every query
// here used to carry `{ timeout: 15_000 }`, which stayed 15 s under coverage
// while every other budget tripled, and on 2026-12-05 (PR 3269 CI, shard 5/5)
// the writer-controls test waited out those 15 s with the detail read still in
// flight and the toolbar empty. Measured: on a loaded laptop under coverage,
// render to the export button alone takes ~11 s; CI's 4-vCPU shard runs this
// file twice as slowly.
vi.setConfig({ testTimeout: testTimeout(30_000) });

/**
 * The agent's name is the shell's crumb (`Agents ▸ My Agent`), not a heading
 * of the page's own: the probe shows what the shell's title row would say.
 */
function CrumbProbe(): ReactElement {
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

// This page's real `CreateAgentForm` mounts a CodeMirror-backed field
// (`InstructionsInput`), which needs both stubs `installCodeMirrorTestPolyfills`
// installs — see that file's doc comment. Without it, jsdom throws out of a
// `requestAnimationFrame` callback (`TypeError: textRange(...).getClientRects
// is not a function`) on every render pass after mount, an unhandled
// rejection vitest can report as a failed run independent of the test's own
// assertions. Reproduced on CI shard 10 for the newly added Tools-panel
// tests below, though the same mount runs — and can throw — in every test in
// this file.
installCodeMirrorTestPolyfills();

/*
 * This file mounts the REAL agent edit route — router, query client, the whole
 * configuration panel — so its first paint waits on the detail read plus every
 * query the panel's own sections fire. Adding the Information section (#846)
 * gave it one more, and CI unit shard 5 then failed `renders the Save/Cancel
 * bar once loaded` on `findByTestId('agent-save-button')` at Testing Library's
 * 1 s default while the same command passed locally: the gap is v8 coverage
 * instrumentation on the CI runner, not the assertion.
 *
 * The sibling page that already mounted this section needed exactly this and
 * says so — `pages/pipelines/EditPipeline.test.tsx:21-30`. Same remedy, same
 * numbers, so the two composition-root suites cannot drift apart.
 */
configure({ asyncUtilTimeout: testTimeout(15_000) });
vi.setConfig({ testTimeout: testTimeout(30_000) });

const globals = globalThis as unknown as Record<string, unknown>;

/** Same fixture shape the shared hook's tests establish for this exact config surface. */
function setPublicProjectId(publicProjectId: string): void {
  globals['elitea_ui_config'] = {
    vite_server_url: 'https://elitea.example',
    vite_base_uri: '/',
    vite_public_project_id: publicProjectId,
  };
  resetConfigForTests();
}

function detail(
  overrides: {
    versions?: {
      id: string;
      name: string;
      status: string;
      agent_type: string;
      created_at: string;
    }[];
  } = {},
) {
  return {
    id: '00000042-0000-4000-8001-000000000000',
    name: 'My Agent',
    description: 'A helpful agent',
    icon: '',
    owner_id: 'user-1',
    created_at: '2026-01-01T00:00:00Z',
    versions: overrides.versions ?? [
      {
        id: '00000001-0000-4000-8001-000000000000',
        name: 'base',
        status: 'draft',
        agent_type: 'classic',
        created_at: '2026-01-01T00:00:00Z',
      },
    ],
    version_details: {
      id: '00000001-0000-4000-8001-000000000000',
      application_id: '00000042-0000-4000-8001-000000000000',
      name: 'base',
      status: 'draft',
      instructions: 'Be helpful.',
      conversation_starters: ['Hi there'],
    },
  };
}

/**
 * `detail()` plus one stored tag (#345). The version-detail read emits
 * `{id, name, data}` per tag — the shape `versionTags` builds in
 * services/elitea-main/internal/api/v2/applications/handler.go.
 */
function detailWithTags() {
  const base = detail();
  return {
    ...base,
    version_details: {
      ...base.version_details,
      tags: [{ id: '00000004-0000-4000-8001-000000000000', name: 'finance', data: null }],
    },
  };
}

/** `detail()` plus one attached toolkit: `id` and `tool_id` both name the toolkit. */
function detailWithTools() {
  const base = detail();
  return {
    ...base,
    version_details: {
      ...base.version_details,
      tools: [
        {
          id: '00000077-0000-4000-8001-000000000000',
          tool_id: '00000077-0000-4000-8001-000000000000',
          entity_type: 'agent',
          name: 'Github',
          type: 'github',
          config: {},
        },
      ],
      meta: {},
    },
  };
}

/**
 * The model catalogue the Advanced-settings picker reads. Served for every
 * test here — the page mounts the picker unconditionally, and
 * `src/test/setup.ts` runs msw with `onUnhandledRequest: 'error'`.
 * `project_id` is spelled as a string because that is what `ConfigModel`
 * declares, while the Go catalogue marshals an int32.
 */
const CATALOGUE = {
  items: [
    { name: 'gpt-4o', display_name: 'GPT-4o', project_id: '00000009-0000-4000-8001-000000000000', default: true },
    { name: 'qwen3.5', display_name: 'Qwen 3.5', project_id: '00000009-0000-4000-8001-000000000000' },
  ],
  default_model_name: 'gpt-4o',
};

/** Answers both save calls `useSaveVersion` issues, capturing the version PUT's body. */
function captureVersionSave(sink: Record<string, unknown>[]): void {
  server.use(
    http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', async ({ request }) => {
      sink.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', name: 'base', status: 'draft' }, { status: 201 });
    }),
    http.put('*/elitea_core/application/prompt_lib/:projectId/:id', () => HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000' }, { status: 201 })),
  );
}

/**
 * Opens the AGENT's model menu (the configuration panel's; the test chat beside
 * it has a model picker of its own, #1974) and picks a row by its catalogue display name.
 */
async function chooseModel(user: ReturnType<typeof userEvent.setup>, displayName: string): Promise<void> {
  const panel = await screen.findByTestId('edit-application-configuration-tab-panel');
  await user.click(await within(panel).findByTestId('model-selector-name'));
  await user.click(await screen.findByRole('option', { name: new RegExp(displayName) }));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    // The owner's write rights: the editor is read-only without them (issue 3509).
    editorGrants(),
    http.get('*/configurations/models/:projectId', () => HttpResponse.json(CATALOGUE)),
    // The Chat button resolves the signed-in user to add the USER participant
    // (the resolver's author join needs it), so every render of this page now
    // issues the author read.
    http.get('*/social/author*', () => HttpResponse.json({ id: '00000006-0000-4000-8001-000000000000', name: 'E2E Chat Driver', avatar: '' })),
    // Every render also reads the AI-edit service prompts (their types and
    // the project's configurations) and the read-aloud voices of the test
    // chat. Unanswered, each one went to MSW's unhandled-request error on
    // every render of every test here: a logged error, a failed query and
    // the page's error paths re-rendering, on a page whose first paint is
    // already most of a CI test budget. Answered empty: none of these tests
    // asserts on them.
    http.get('*/configurations/available/', () => HttpResponse.json([])),
    http.get('*/configurations/configurations/:projectId', () =>
      HttpResponse.json({ items: [], total: 0, shared: { items: [], total: 0 } }),
    ),
    http.get('*/configurations/tts_voices/:projectId', () => HttpResponse.json({ voices: [] })),
  );
});

afterEach(() => {
  resetGeneratedClient();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
});

describe('EditApplication', () => {
  it('names the page after the application in the shell title row once it loads', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    // The configuration panel renders the real `CreateAgentForm` (several MUI
    // accordions), so the first paint is heavy and the crumb shows the
    // fallback "Agent" until the detail resolves.
    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('My Agent'));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Back' })).toBeNull();
  });

  it('renders the configuration tab panel with the real agent fields in it', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    // Asserting the panel is `toBeInTheDocument()` is what let this page ship a
    // self-closing `<Box data-testid=… />` for so long — an empty div is in the
    // document. Assert it CONTAINS the fields, so a hollow panel fails here
    // rather than waiting for an E2E journey to notice.
    const panel = await screen.findByTestId('edit-application-configuration-tab-panel');
    expect(await screen.findByTestId('agent-name-input')).toBeInTheDocument();
    expect(panel).toContainElement(screen.getByTestId('agent-name-input'));
    expect(panel).toContainElement(screen.getByTestId('agent-description-input'));
  });

  it('shows the not-found state when the URL version is not in the versions list', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000/00000999-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    // The not-found state renders only after the detail fetch settles and
    // the version list is resolved; under CI coverage instrumentation that
    // takes longer than Testing Library's 1 s default (shard 2 on 26ad27cc).
    expect(await screen.findByText('Version not found')).toBeInTheDocument();
  });

  it('skips the not-found check when isFromCreation=true', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    // Navigated to imperatively (rather than embedding `?isFromCreation=true`
    // directly in the initial memory-history entry) so the query string goes
    // through TanStack Router's own typed `navigate()` — the same API this
    // unit's pages themselves use — instead of relying on how
    // `createMemoryHistory`'s `initialEntries` parses a combined path+query
    // string, which this fixture found does NOT reliably populate
    // `location.search` for a cold `initialEntries` string.
    const { router } = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000/00000999-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    await waitFor(() => expect(screen.getByText('Version not found')).toBeInTheDocument());

    await router.navigate({
      to: '/agents/$tab/$agentId/$version',
      params: { tab: 'all', agentId: '00000042-0000-4000-8001-000000000000', version: '00000999-0000-4000-8001-000000000000' },
      search: { isFromCreation: 'true' },
      replace: true,
    });

    await waitFor(() => expect(screen.getByText('My Agent')).toBeInTheDocument());
    expect(screen.queryByText('Version not found')).not.toBeInTheDocument();
  });

  /*
   * #1980 — after Create → Save the page opened with the right half EMPTY and
   * no conversation. The test chat is mounted in that column, and the agent's
   * name is in the shell's crumbs, straight after the creation navigation.
   */
  it('shows the agent test chat beside the form and the agent name in the crumbs right after creation', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const { router } = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    await router.navigate({
      to: '/agents/$tab/$agentId',
      params: { tab: 'all', agentId: '00000042-0000-4000-8001-000000000000' },
      search: { isFromCreation: 'true' },
      replace: true,
    });

    const pane = await screen.findByTestId('edit-application-test-pane');
    expect(within(pane).getByTestId('agent-test-chat')).toBeInTheDocument();
    expect(await within(pane).findByTestId('chat-message-input')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('My Agent'));
  });

  it('keeps the form full width, with no test chat, for a read-only public view', async () => {
    setPublicProjectId('00000009-0000-4000-8001-000000000000');
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

    await screen.findByTestId('edit-application-configuration-tab-panel');
    expect(screen.queryByTestId('edit-application-test-pane')).not.toBeInTheDocument();
  });

  it('renders the Save/Discard bar once loaded', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    expect(await screen.findByTestId('agent-save-button')).toBeInTheDocument();
    // Issue 3396: the edit page says Discard (the create page keeps Cancel).
    expect(screen.getByTestId('discard-button')).toHaveTextContent('Discard');
    expect(screen.queryByText('Cancel', { selector: 'button' })).not.toBeInTheDocument();
  });

  /*
   * #134 — the page fetched `versions[]` and spent it exclusively on
   * `useIsVersionNotFound`'s 404 check; nothing on screen ever showed a
   * version. Both of these assert on the MOUNTED control, not on a component
   * existing somewhere in the tree, which is precisely the distinction that
   * the dead `SaveNewVersionButton` (zero importers) slipped through.
   */
  it("mounts the version selector and lists the agent's versions", async () => {
    server.use(
      getGetApplicationMockHandler(
        detail({
          versions: [
            {
              id: '00000001-0000-4000-8001-000000000000',
              name: 'base',
              status: 'draft',
              agent_type: 'classic',
              created_at: '2026-01-01T00:00:00Z',
            },
            {
              id: '2',
              name: 'v1',
              status: 'draft',
              agent_type: 'classic',
              created_at: '2026-01-02T00:00:00Z',
            },
          ],
        }),
      ),
    );
    const user = userEvent.setup();
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    await user.click(await screen.findByTestId('version-selector-trigger'));

    const items = await screen.findAllByRole('menuitem');
    // #147 put two COMMAND items ("Set as default", "Delete version") in the
    // same menu; every command item carries a test id, so filtering on its
    // absence keeps this an assertion about the version rows alone.
    const versionRows = items.filter((item) => item.dataset['testid'] === undefined);
    // Issue 1990: named versions first, `base` at the bottom.
    expect(versionRows.map((item) => item.textContent)).toEqual([
      expect.stringContaining('v1'),
      expect.stringContaining('base'),
    ]);

    /*
     * #147 — and the set-default item must be reachable FROM THIS PAGE, not
     * merely exported. JRNY-015's middle step had a route, a handler, a repo
     * write and a generated client, and no mount point; asserting it only in
     * `features/agents`' own test would have gone green against exactly the
     * gap the issue reports.
     */
    expect(screen.getByTestId('agent-version-set-default')).toBeInTheDocument();
  });

  it('mounts "Save As Version" for an owner and withholds it from a read-only viewer', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const owner = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    expect(await owner.findByRole('button', { name: /save as version/i })).toBeInTheDocument();
    owner.unmount();

    setPublicProjectId('00000009-0000-4000-8001-000000000000');
    const viewer = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    await viewer.findByTestId('version-selector-trigger');
    expect(viewer.queryByRole('button', { name: /save as version/i })).not.toBeInTheDocument();
    // Two mounts, each waiting up to the file's query ceiling: twice that is more than the file's test budget.
  }, testTimeout(60_000));

  it('issue 3396: Discard stays disabled until something changes, and the page stays mounted', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const user = userEvent.setup();
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    const discard = await screen.findByTestId('discard-button');
    expect(discard).toBeDisabled();
    await user.type(await screen.findByTestId('agent-description-input'), ' edited');
    await waitFor(() => expect(screen.getByTestId('discard-button')).toBeEnabled());

    expect(screen.getByTestId('edit-application-configuration-tab-panel')).toBeInTheDocument();
  });

  it('hides the Save/Discard bar for a read-only viewer of a public agent (viewing under the public project)', async () => {
    setPublicProjectId('00000042-0000-4000-8001-000000000000');
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/latest/00000042-0000-4000-8001-000000000000', {
      projectId: '00000042-0000-4000-8001-000000000000',
    });

    await screen.findByText('My Agent');
    expect(screen.queryByTestId('agent-save-button')).not.toBeInTheDocument();
    expect(screen.queryByTestId('discard-button')).not.toBeInTheDocument();
  });

  it('still renders the Save/Discard bar for the same agent when the selected project is NOT the public project', async () => {
    setPublicProjectId('00000042-0000-4000-8001-000000000000');
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    expect(await screen.findByTestId('agent-save-button')).toBeInTheDocument();
    expect(screen.getByTestId('discard-button')).toBeInTheDocument();
  });

  it('shows a dedicated not-found page when the application-detail fetch 404s (e.g. a deleted/nonexistent agent)', async () => {
    server.use(
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', () =>
        HttpResponse.json({ error: 'not found' }, { status: 404 }),
      ),
    );
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000999-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    expect(await screen.findByText('Agent not found')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-save-button')).not.toBeInTheDocument();
    expect(screen.queryByTestId('edit-application-configuration-tab-panel')).not.toBeInTheDocument();
  });

  it('shows a save-error banner (instead of nothing) when a save attempt fails', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    // elitea_issues #5107/#5922/#5987 — Save is now gated on `isDirty` too,
    // so an edit is required before the button is even clickable. The form
    // renders `disabled` until the detail fetch settles (typing before then
    // is dropped), so wait for a field the loaded response populates first.
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    await user.type(screen.getByTestId('agent-description-input'), '!');

    const saveButton = await screen.findByTestId('agent-save-button');
    server.use(
      http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', () =>
        HttpResponse.json({ error: 'boom' }, { status: 500 }),
      ),
    );
    await waitFor(() => expect(saveButton).toBeEnabled());
    await user.click(saveButton);

    expect(await screen.findByText('Failed to save your changes.')).toBeInTheDocument();
  });

  /*
   * #307, end to end through the page's REAL composition — the half
   * `lib/useEditApplicationForm.test.tsx`'s payload tests cannot reach.
   * Those drive `applyFieldChange` directly, so they prove the SAVE carries
   * an edit but not that a keystroke ever gets there; the actual reported
   * defect was in between, in `useEditApplicationEditorBridge`'s
   * `if (path !== 'name' && path !== 'description') return`. Typing into the
   * rendered input and reading the request body off the wire is the only
   * assertion that fails if EITHER half regresses.
   */
  it('persists a typed welcome message: the keystroke reaches the version PUT body, not just the screen', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const versionBodies: Record<string, unknown>[] = [];
    server.use(
      http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', async ({ request }) => {
        versionBodies.push((await request.json()) as Record<string, unknown>);
        return HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', name: 'base', status: 'draft' }, { status: 201 });
      }),
      http.put('*/elitea_core/application/prompt_lib/:projectId/:id', () => HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000' }, { status: 201 })),
    );
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    const welcomeInput = await screen.findByTestId('agent-welcome-message-input');
    // The whole form renders `disabled` while the detail fetch is in flight,
    // and the panel mounts before it settles — typing into it at that point
    // is silently dropped. Wait for a field the response populates, which is
    // the only observable "the agent has loaded" signal on this page.
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    await user.type(welcomeInput, 'Hello!');
    // `toHaveValue` alone is exactly the assertion that used to pass against
    // the broken page: `WelcomeMessageInput` keeps its own local mirror, so
    // the text appeared on screen whether or not anything received it.
    expect(welcomeInput).toHaveValue('Hello!');

    await user.click(await screen.findByTestId('agent-save-button'));

    await waitFor(() => expect(versionBodies).toHaveLength(1));
    expect(versionBodies[0]?.['welcome_message']).toBe('Hello!');
  });

  it('persists a renamed agent through the application PUT, which the page never called before issue 307', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const applicationBodies: Record<string, unknown>[] = [];
    server.use(
      http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', () =>
        HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', name: 'base', status: 'draft' }, { status: 201 }),
      ),
      http.put('*/elitea_core/application/prompt_lib/:projectId/:id', async ({ request }) => {
        applicationBodies.push((await request.json()) as Record<string, unknown>);
        return HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000' }, { status: 201 });
      }),
    );
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    const nameInput = await screen.findByTestId('agent-name-input');
    await waitFor(() => expect(nameInput).toHaveValue('My Agent'));

    // paste, not type. `user.type('Renamed Agent')` dispatches 13 keystrokes
    // and re-renders this page's whole accordion tree on each one; the claim
    // under test is that the name reaches the PUT body, which one input event
    // proves just as well. Measured on CI: this test reported 5172ms against
    // the 5000ms default and reddened shard 10, while taking ~900ms locally.
    await user.clear(nameInput);
    await user.click(nameInput);
    await user.paste('Renamed Agent');

    await user.click(await screen.findByTestId('agent-save-button'));

    await waitFor(() => expect(applicationBodies).toHaveLength(1));
    expect(applicationBodies[0]?.['name']).toBe('Renamed Agent');
    // A scoped budget rather than a global testTimeout bump: raising the
    // default in vitest.config.ts would hide slowness creep across the whole
    // suite. CI runs this file roughly 7x slower than a laptop.
  });

  /*
   * #307 — the conversation-starters field was the ONE field this page
   * always sent and the ONE field it had no input for: `CreateAgentForm`
   * carried an empty `conversationStartersSlot`. Typing into the now-mounted
   * editor and reading the PUT body is the assertion that fails if either
   * the mount or the `version_details.conversation_starters` routing
   * regresses; `getByTestId(...)` alone would pass against an editor wired
   * to nothing.
   */
  it('persists an edited conversation starter: the keystroke reaches the version PUT body', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const versionBodies: Record<string, unknown>[] = [];
    server.use(
      http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', async ({ request }) => {
        versionBodies.push((await request.json()) as Record<string, unknown>);
        return HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', name: 'base', status: 'draft' }, { status: 201 });
      }),
      http.put('*/elitea_core/application/prompt_lib/:projectId/:id', () => HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000' }, { status: 201 })),
    );
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    const starterInput = await screen.findByTestId('agent-conversation-starter-input');
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    // Seeded from the fixture — proof the editor READS the version, before
    // anything is proved about writing it.
    expect(starterInput).toBeVisible();
    expect(starterInput).toHaveValue('Hi there');

    await user.type(starterInput, ' friend');
    await user.click(await screen.findByTestId('agent-save-button'));

    await waitFor(() => expect(versionBodies).toHaveLength(1));
    expect(versionBodies[0]?.['conversation_starters']).toEqual(['Hi there friend']);
  });

  it('adds a new conversation starter and sends both of them', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const versionBodies: Record<string, unknown>[] = [];
    server.use(
      http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', async ({ request }) => {
        versionBodies.push((await request.json()) as Record<string, unknown>);
        return HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', name: 'base', status: 'draft' }, { status: 201 });
      }),
      http.put('*/elitea_core/application/prompt_lib/:projectId/:id', () => HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000' }, { status: 201 })),
    );
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    await screen.findByTestId('agent-conversation-starter-add');
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    await user.click(screen.getByTestId('agent-conversation-starter-add'));
    await user.type(screen.getAllByTestId('agent-conversation-starter-input')[1]!, 'Second');

    await user.click(await screen.findByTestId('agent-save-button'));

    await waitFor(() => expect(versionBodies).toHaveLength(1));
    expect(versionBodies[0]?.['conversation_starters']).toEqual(['Hi there', 'Second']);
  });

  /*
   * #307 — export/delete/version-delete were fully built with zero
   * importers. These assert the mount and its read-only gate; the controls'
   * own behaviour is covered by their own suites.
   */
  it('mounts the export, delete and version-delete controls for a writer', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    // Test ids, not role or label queries: those walk the whole tree on every
    // poll, and on this page that alone ran past the 30s budget (PR 2057 CI)
    // and later the 60s one (PR 3600 CI, shard 5/5). The aria-label is
    // asserted once the button is found.
    const exportButton = await screen.findByTestId('export-application-button');
    expect(exportButton).toBeVisible();
    expect(exportButton).toHaveAttribute('aria-label', 'export agent');
    expect(screen.getByTestId('delete-application-button')).toHaveAttribute('aria-label', 'delete entity');
    // #147 moved version-delete INTO the version menu, where the baseline
    // puts it, so the menu has to be opened to see it. That the page still
    // reaches it is the assertion; the item's own rules are covered by
    // `features/agents/ui/AgentVersionControls.test.tsx`.
    await userEvent.click(screen.getByTestId('version-selector-trigger'));
    expect(screen.getByTestId('agent-version-delete')).toBeVisible();
  }, testTimeout(60_000));
  // ^ A scoped budget: under coverage this page's first render alone took most
  // of the file's 30s default on a loaded runner (PR 2066 CI, shard 5/5: the
  // whole file ran 306s), so the first-paint query plus the menu click ran past
  // it while correct.

  it('hides the export, delete and version-delete controls from a read-only viewer of a public agent', async () => {
    setPublicProjectId('00000042-0000-4000-8001-000000000000');
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/latest/00000042-0000-4000-8001-000000000000', {
      projectId: '00000042-0000-4000-8001-000000000000',
    });

    await screen.findByText('My Agent');
    expect(screen.queryByRole('button', { name: /export agent/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /delete entity/i })).not.toBeInTheDocument();
    // The version menu still opens for a read-only viewer — it lists the
    // versions — and it must carry no delete item inside it (#147).
    await userEvent.click(screen.getByTestId('version-selector-trigger'));
    expect(screen.queryByTestId('agent-version-delete')).not.toBeInTheDocument();
  });

  /*
   * #307's last piece — the Tools panel. `detail()` above carries no
   * `tools`, so these use their own fixture; the panel's own attach/detach
   * WIRE behaviour is covered in `features/agents/ui/AgentToolsPanel.test.tsx`
   * (the two PATCH assertions), and these two assert the MOUNT and its
   * read-only gate on the real page.
   */
  it("mounts the Tools panel inside the configuration panel, with the version's attached tools on screen", async () => {
    server.use(getGetApplicationMockHandler(detailWithTools()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    const card = await screen.findByTestId('agent-toolkit-card');
    // Visible, not merely present: the panel this page shipped before #307
    // was a self-closing empty Box that satisfied toBeInTheDocument().
    expect(card).toBeVisible();
    expect(screen.getByText('Github')).toBeVisible();
    expect(screen.getByTestId('edit-application-configuration-tab-panel')).toContainElement(card);
    expect(screen.getByTestId('agent-add-toolkit-button')).toBeVisible();
  });

  /*
   * #345 — the tag control, asserted from the page's REAL composition root.
   *
   * `AgentTagEditor` was fully written and reachable by nobody: an
   * unexported local of `features/agents/ui/ApplicationEditForm.tsx`, a file
   * no page renders. `CreateAgentForm` had declared the `tagsSlot` prop for
   * it all along and this page passed nothing into it, so a stored tag was
   * invisible and a tag edit was impossible. These two tests fail the moment
   * the slot stops being supplied — a component test of `AgentTagEditor`
   * alone would keep passing, which is exactly how it shipped unmounted.
   */
  it("mounts the tag editor in the configuration panel with the version's stored tags on screen", async () => {
    server.use(getGetApplicationMockHandler(detailWithTags()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    const panel = await screen.findByTestId('edit-application-configuration-tab-panel');
    // The label proves the control itself is mounted; the chip proves it is
    // bound to the version's stored tags rather than rendering empty.
    expect(await screen.findByLabelText('Tags')).toBeInTheDocument();
    const chip = await screen.findByText('finance');
    expect(chip).toBeVisible();
    expect(panel).toContainElement(chip);
  });

  // ADR-0080 (#5029, closes #4955): the Auto-discovery switch is in the General section, under the description.
  it('mounts the Auto-discovery switch in the General section, on for a version that stores no value', async () => {
    server.use(getGetApplicationMockHandler(detailWithTags()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    const panel = await screen.findByTestId('edit-application-configuration-tab-panel');
    const toggle = await screen.findByRole('switch', { name: 'Auto-discovery' });
    expect(panel).toContainElement(toggle);
    expect(toggle).toBeChecked();
  });

  it('sends a typed tag to the version PUT body, alongside the stored one', async () => {
    server.use(getGetApplicationMockHandler(detailWithTags()));
    const versionBodies: Record<string, unknown>[] = [];
    server.use(
      http.put('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', async ({ request }) => {
        versionBodies.push((await request.json()) as Record<string, unknown>);
        return HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', name: 'base', status: 'draft' }, { status: 201 });
      }),
      http.put('*/elitea_core/application/prompt_lib/:projectId/:id', () => HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000' }, { status: 201 })),
    );
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    const tagsInput = await screen.findByLabelText('Tags');
    // Same "wait for a field the response populates" gate the welcome-message
    // test documents: the whole form is `disabled` until the detail settles.
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    await user.type(tagsInput, 'newtag{Enter}');

    await user.click(await screen.findByTestId('agent-save-button'));

    await waitFor(() => expect(versionBodies).toHaveLength(1));
    // The whole list reaches the wire, not just the edit: the handler
    // REPLACES the association rows, so a body carrying only the new name
    // would silently delete the stored one.
    expect(versionBodies[0]?.['tags']).toEqual([{ id: '00000004-0000-4000-8001-000000000000', name: 'finance' }, { name: 'newtag' }]);
  });

  it('exposes the agent through MCP by adding the existing exact tag contract', async () => {
    server.use(getGetApplicationMockHandler(detailWithTags()));
    const versionBodies: Record<string, unknown>[] = [];
    captureVersionSave(versionBodies);
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    const toggle = await screen.findByRole('switch', {
      name: 'Enable MCP access',
    });
    expect(toggle).not.toBeChecked();

    await user.click(toggle);
    await user.click(await screen.findByTestId('agent-save-button'));

    await waitFor(() => expect(versionBodies).toHaveLength(1));
    expect(versionBodies[0]?.['tags']).toEqual([{ id: '00000004-0000-4000-8001-000000000000', name: 'finance' }, { name: 'mcp' }]);
  });

  it('offers a read-only viewer neither tool control (no attach menu, remove disabled)', async () => {
    setPublicProjectId('00000042-0000-4000-8001-000000000000');
    server.use(getGetApplicationMockHandler(detailWithTools()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/latest/00000042-0000-4000-8001-000000000000', {
      projectId: '00000042-0000-4000-8001-000000000000',
    });

    await screen.findByTestId('agent-toolkit-card');
    expect(screen.queryByTestId('agent-add-toolkit-button')).not.toBeInTheDocument();
    expect(screen.getByTestId('agent-toolkit-delete-button')).toBeDisabled();
  });

  /*
   * The picker's own behaviour lives in `widgets/agent-model-settings`; what
   * these pin is this page's wiring — the slot is mounted, a stored model
   * comes back on load, a picked one reaches the version PUT, and the nav
   * blocker can see the change. A slot prop that is declared and never
   * rendered is this codebase's recurring defect (#126/#129/#134).
   */
  it('mounts the model picker, showing the project default for a version that pins none', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    await waitFor(() => {
      const picks = screen.getAllByText('GPT-4o');
      expect(picks).toHaveLength(2);
      picks.forEach((el) => expect(el).toBeVisible());
    });
  });

  it('reads a stored model back onto the picker instead of the project default', async () => {
    const base = detail();
    server.use(
      getGetApplicationMockHandler({
        ...base,
        version_details: {
          ...base.version_details,
          llm_settings: {
            model_name: 'qwen3.5',
            model_project_id: '00000009-0000-4000-8001-000000000000',
            max_tokens: -1,
            temperature: 0.6,
          },
        },
      }),
    );
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });

    // Two views of one setting: the form's picker and the test chat's composer both show the stored model.
    await waitFor(() => expect(screen.getAllByText('Qwen 3.5')).toHaveLength(2));
  });

  it('sends a newly picked model in the version PUT body, with the model project as a GUID', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const bodies: Record<string, unknown>[] = [];
    captureVersionSave(bodies);
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    await waitFor(() => expect(screen.getAllByText('GPT-4o')).toHaveLength(2));
    // The whole form renders `disabled` until the detail fetch settles, so a
    // click before then is dropped — wait for a field the response populates.
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    await chooseModel(user, 'Qwen 3.5');
    await user.click(await screen.findByTestId('agent-save-button'));

    await waitFor(() => expect(bodies).toHaveLength(1));
    const settings = bodies[0]?.['llm_settings'] as Record<string, unknown> | undefined;
    expect(settings?.['model_name']).toBe('qwen3.5');
    expect(settings?.['model_project_id']).toBe('00000009-0000-4000-8001-000000000000');
    expect(typeof settings?.['model_project_id']).toBe('string');
  });

  it('leaves llm_settings off the PUT body for a version that names no model and was not re-pointed', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const bodies: Record<string, unknown>[] = [];
    captureVersionSave(bodies);
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    await waitFor(() => expect(screen.getAllByText('GPT-4o')).toHaveLength(2));
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    // elitea_issues #5107/#5922/#5987 — Save is now gated on `isDirty` too;
    // an UNRELATED edit (never touching the model picker) is what this test
    // is about proving llm_settings stays off the body for.
    await user.type(screen.getByTestId('agent-description-input'), '!');
    await waitFor(() => expect(screen.getByTestId('agent-save-button')).toBeEnabled());
    await user.click(await screen.findByTestId('agent-save-button'));

    await waitFor(() => expect(bodies).toHaveLength(1));
    // Rendering the catalogue default must not author it: an empty
    // `llm_settings` is what leaves the platform's own fallback in charge,
    // and that fallback is why agent chat works today.
    expect(bodies[0]).not.toHaveProperty('llm_settings');
  });

  it('arms the unsaved-changes guard when only the model is changed (#133)', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    const user = userEvent.setup();

    await waitFor(() => expect(screen.getAllByText('GPT-4o')).toHaveLength(2));
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    expect(useNavBlockerStore.getState().isBlockNav).toBe(false);

    await chooseModel(user, 'Qwen 3.5');

    await waitFor(() => expect(useNavBlockerStore.getState().isBlockNav).toBe(true));
  });

  /*
   * #846 — the Information accordion. `features/agents/ui/
   * ApplicationInformation.tsx` was ported, exported and unit-tested, and its
   * ONLY production caller was `pages/pipelines/ui/
   * EditPipelineConfigurationPanel.tsx`. The agent editor — the screen the
   * baseline writes it for (`ApplicationConfigurationForm.jsx:72`) — never
   * mounted it, so the ids a person needs to wire an external caller were
   * unreachable and 17 legacy UI tests timed out on `agent-information-section`.
   *
   * Asserted from the ROUTE, not by rendering the panel directly: a panel-level
   * test cannot see this defect at all. Both halves were correct; only the
   * composition was missing, which is exactly the class
   * `EditApplicationToolsPanel`/`AgentTagEditor` already record in this file.
   */
  it('mounts the Information section inside the configuration panel, showing the ids the detail read carries', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

    const panel = await screen.findByTestId('edit-application-configuration-tab-panel');
    const information = await screen.findByTestId('agent-information-section');
    // `toContainElement`, not merely "on screen": the defect was a missing
    // mount point in THIS panel, and a section rendered anywhere else in the
    // page would satisfy a bare presence check.
    expect(panel).toContainElement(information);

    // The rows, not just the accordion. An empty accordion is in the document.
    // Both values come from the SAME detail read the rest of the panel is
    // driven by — `id` off the application, `version_details.id` off the open
    // version — which is what makes them the ids an external caller needs.
    // `find`, not `get`: the section mounts with the detail read still in
    // flight (the agent id comes from the URL, the version id from the
    // server), so a synchronous read here passes on the id the URL already
    // knew and never waits for the one the panel is being tested for.
    expect(await within(information).findByText('Version ID:')).toBeInTheDocument();
    expect(within(information).getByText('Agent ID:')).toBeInTheDocument();
    expect(within(information).getByTestId('copy-id')).toHaveTextContent('00000042-0000-4000-8001-000000000000');
    expect(within(information).getByText('00000001-0000-4000-8001-000000000000')).toBeInTheDocument();

    // An agent is not a pipeline: the trigger rows and the "Show pipeline"
    // link stay off, and no `pipeline_trigger` request is made (msw runs with
    // `onUnhandledRequest: 'error'`, so one would fail this test outright).
    expect(within(information).queryByText('Trigger:')).not.toBeInTheDocument();
    expect(within(information).queryByText('Pipeline:')).not.toBeInTheDocument();
  });

  it('names the origin agent in the Information section when the open version was forked', async () => {
    const forked = detail();
    server.use(
      http.get('*/elitea_core/application/prompt_lib/:projectId/:applicationId', ({ params }) =>
        // The fork's ORIGIN is a different application in a different project.
        // Answering both reads from one handler is what proves the panel asks
        // for the parent at all: a panel that passed its own ids would read
        // back "My Agent" and fail the assertion below.
        params['applicationId'] === '00000007-0000-4000-8001-000000000000'
          ? HttpResponse.json({ id: '00000007-0000-4000-8001-000000000000', name: 'Origin Agent', versions: [], version_details: { id: '3', application_id: '00000007-0000-4000-8001-000000000000', name: 'base', status: 'draft' } })
          : HttpResponse.json({
              ...forked,
              version_details: { ...forked.version_details, meta: { parent_project_id: '00000005-0000-4000-8001-000000000000', parent_entity_id: '00000007-0000-4000-8001-000000000000' } },
            }),
      ),
    );
    renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

    const information = await screen.findByTestId('agent-information-section');
    expect(await within(information).findByText('Forked from:')).toBeInTheDocument();
    expect(await within(information).findByText('Origin Agent')).toBeInTheDocument();
  });
});

describe('leaving the editor', () => {
  /**
   * Measured defect: the bar's discard opened the "discard changes?" dialog, Discard
   * reverted the fields, and the user was STILL on the edit page — the modal
   * closed editing in neither of its two buttons. Confirming the discard now
   * leaves for the list, matching the create page's Cancel.
   */
  it('confirming the discard dialog navigates back to the agents list', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const user = userEvent.setup();
    const { router } = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

    // Wait for the toolbar first: it renders once the detail has loaded, and the
    // load resets the form, so an edit typed before it would be wiped and leave
    // Discard disabled (issue 3396: disabled while clean).
    await screen.findByTestId('discard-button');
    // One paste, not per-key typing: each keystroke re-renders the whole
    // editor, which on a loaded CI shard ran this test past its 30s budget
    // (PR 3600 CI, shard 5/5). Any change makes the form dirty.
    await user.click(screen.getByTestId('agent-description-input'));
    await user.paste(' edited');
    // Test ids and text, not role: see the next case for why role queries are too slow on this page.
    await waitFor(() => expect(screen.getByTestId('discard-button')).toBeEnabled());
    await user.click(screen.getByTestId('discard-button'));
    // The bar's trigger and the dialog's confirm both read 'Discard': scope to the dialog.
    const question = await screen.findByText('Are you sure you want to discard changes?');
    const dialog = question.closest('[role="dialog"]') as HTMLElement;
    await user.click(within(dialog).getByText('Discard', { selector: 'button' }));

    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/agents/all');
    });
    // #133 — the discard itself must not be prompted about: the navigation
    // happened, so the app-wide blocker was disarmed first.
    expect(useNavBlockerStore.getState().isBlockNav).toBe(false);
  });

  it('dismissing the discard dialog stays on the edit page', async () => {
    server.use(getGetApplicationMockHandler(detail()));
    const user = userEvent.setup();
    const { router } = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

    // The form's inputs render before the detail fetch settles, but the
    // toolbar (and its Discard) waits for `!isFetching` — await the BUTTON,
    // not a form field, or this races the fetch.
    //
    // By test id, not role: a polled `findByRole` recomputes accessible roles over the whole editor
    // on every retry, which under CI coverage ran this file to 400 s and this case past its 30 s
    // budget. The test-id query is the same assertion at a fraction of the cost.
    await screen.findByTestId('discard-button');
    // Discard is enabled only once something changed (issue 3396).
    await user.type(screen.getByTestId('agent-description-input'), ' edited');
    await user.click(screen.getByTestId('discard-button'));
    const question = await screen.findByText('Are you sure you want to discard changes?');
    const dialog = question.closest('[role="dialog"]') as HTMLElement;
    await user.click(within(dialog).getByText('Cancel', { selector: 'button' }));

    expect(router.state.location.pathname).toBe('/agents/all/00000042-0000-4000-8001-000000000000');
  });
});

describe('talking to the agent', () => {
  /**
   * "How to talk to agent?" — the page used to offer no way at all. The Chat
   * button creates a conversation, attaches THIS agent as a participant, and
   * lands in the chat surface. The participant body is the assertion that
   * matters: `entity_settings.version_id` is what the agent resolver joins
   * the version through (`agent_chat.sql`), and a participant without it
   * answers 422 on every turn.
   */
  it('the Chat button creates a conversation with the agent attached and navigates to it', async () => {
    const participantBodies: unknown[] = [];
    server.use(
      getGetApplicationMockHandler(detail()),
      // RAW bodies, no `{data:…}` envelope: `eliteaFetch` wraps the parsed
      // body itself (`mutator.ts` returns `{data: result.data, …}`), so a
      // mock that pre-wraps lands DOUBLE-wrapped and the client reads
      // `conversation.id === undefined` — the #132 shape, from the other side.
      http.post('*/elitea_core/conversations/prompt_lib/:projectId', () =>
        HttpResponse.json({ id: '00000007-0000-4000-8001-000000000000', name: 'My Agent' }, { status: 201 }),
      ),
      http.post('*/elitea_core/participants/prompt_lib/:projectId/:conversationId', async ({ request, params }) => {
        participantBodies.push({
          conversationId: String(params['conversationId']),
          body: await request.json(),
        });
        return HttpResponse.json([], { status: 200 });
      }),
    );
    const user = userEvent.setup();
    const { router } = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

    await user.click(await screen.findByTestId('chat-with-agent-button'));

    await waitFor(() => {
      expect(participantBodies).toHaveLength(1);
    });
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/00000009-0000-4000-8001-000000000000/chat/00000007-0000-4000-8001-000000000000');
    });
    const captured = participantBodies[0] as {
      conversationId: string;
      body: readonly Record<string, unknown>[];
    };
    expect(captured.conversationId).toBe('00000007-0000-4000-8001-000000000000');
    // TWO entries, user first: nothing server-side creates the user mapping
    // on the REST path, and the resolver's author join refuses a
    // conversation without it — the same pair the adhoc send posts.
    expect(captured.body).toHaveLength(2);
    expect(captured.body[0]).toMatchObject({
      entity_name: 'user',
      entity_meta: { id: '00000006-0000-4000-8001-000000000000' },
    });
    expect(captured.body[1]).toMatchObject({
      entity_name: 'application',
      entity_meta: { id: '00000042-0000-4000-8001-000000000000', project_id: '00000009-0000-4000-8001-000000000000' },
      entity_settings: { version_id: '00000001-0000-4000-8001-000000000000' },
    });
  });

  it('a participant the server refuses for its composition shows the server\'s reason (FU-244)', async () => {
    const reason = 'These attachments would create a circular agent reference: "Agent" → "Flow" → "Agent". Remove the circular dependency first.';
    server.use(
      getGetApplicationMockHandler(detail()),
      http.post('*/elitea_core/conversations/prompt_lib/:projectId', () => HttpResponse.json({ id: 'c-7', name: 'Agent' }, { status: 201 })),
      http.post('*/elitea_core/participants/prompt_lib/:projectId/:conversationId', () => HttpResponse.json({ error: reason }, { status: 400 })),
    );
    const user = userEvent.setup();
    const { router } = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

    await user.click(await screen.findByTestId('chat-with-agent-button'));

    expect(await screen.findByText(reason)).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/agents/all/00000042-0000-4000-8001-000000000000');
  });

  it('a failed conversation create surfaces an error and stays on the page', async () => {
    server.use(
      getGetApplicationMockHandler(detail()),
      http.post('*/elitea_core/conversations/prompt_lib/:projectId', () => HttpResponse.json({}, { status: 500 })),
    );
    const user = userEvent.setup();
    const { router } = renderAgentsRoute(withShell(<EditApplication />), '/agents/all/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });

    await user.click(await screen.findByTestId('chat-with-agent-button'));

    expect(await screen.findByText('Failed to open a chat with this agent.')).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/agents/all/00000042-0000-4000-8001-000000000000');
  });

  /**
   * Audit (handoff brief) — same finding as the pipelines twin
   * (`EditPipeline.test.tsx`'s identically-named test, whose doc comment
   * traces the exact TanStack Router/history mechanism): a BLOCKED
   * `navigate()` that the user then CANCELS never commits, so the promise
   * `ChatWithAgentButton` used to `await` never settled either. Measured
   * against the unfixed button: `isStarting` stayed `true` forever the
   * instant Cancel was clicked on the guard's own dialog — "Opening chat…"
   * with no way back short of leaving the page.
   */
  it('recovers the button instead of hanging on "Opening chat…" when the nav-blocker dialog is cancelled', async () => {
    server.use(
      getGetApplicationMockHandler(detail()),
      http.post('*/elitea_core/conversations/prompt_lib/:projectId', () =>
        HttpResponse.json({ id: '00000007-0000-4000-8001-000000000000', name: 'My Agent' }, { status: 201 }),
      ),
      http.post('*/elitea_core/participants/prompt_lib/:projectId/:conversationId', () => HttpResponse.json([], { status: 200 })),
    );
    const user = userEvent.setup();
    // `NavBlockerDialog` isn't part of this fixture's route tree (the real
    // mount point is `AppShell`) — mounted alongside `EditApplication` here
    // so the guard this page arms actually has a consumer to block against,
    // same as the app's real composition.
    const { router } = renderAgentsRoute(
      <>
        <EditApplication />
        <NavBlockerDialog />
      </>,
      '/agents/all/00000042-0000-4000-8001-000000000000',
      { projectId: '00000009-0000-4000-8001-000000000000' },
    );

    await waitFor(() => expect(screen.getAllByText('GPT-4o')).toHaveLength(2));
    await waitFor(() => expect(screen.getByTestId('agent-name-input')).toHaveValue('My Agent'));
    await chooseModel(user, 'Qwen 3.5');
    await waitFor(() => expect(useNavBlockerStore.getState().isBlockNav).toBe(true));

    await user.click(await screen.findByTestId('chat-with-agent-button'));

    // The conversation + participant IS created — the Chat action's own work
    // completed; only the navigation itself is what the guard intercepts.
    await waitFor(() => expect(screen.getByTestId('nav-blocker-dialog')).toBeInTheDocument());
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(screen.queryByTestId('nav-blocker-dialog')).not.toBeInTheDocument());

    // Still on the edit page — the guard did its job.
    expect(router.state.location.pathname).toBe('/agents/all/00000042-0000-4000-8001-000000000000');
    // The button must recover rather than stay wedged on "Opening chat…"
    // forever. A short window is enough: nothing further is ever scheduled
    // to resolve the old code's stuck state, so if this hasn't flipped by
    // now it never will.
    await waitFor(() => expect(screen.getByTestId('chat-with-agent-button')).toBeEnabled(), { timeout: testTimeout(2_000) });
    expect(screen.getByTestId('chat-with-agent-button')).toHaveTextContent('Chat');
  });
});
