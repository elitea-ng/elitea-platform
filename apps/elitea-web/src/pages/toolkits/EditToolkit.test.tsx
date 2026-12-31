import type { ReactElement } from 'react';

import { configure, fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { PageChromeProvider, useShellCrumbs } from '@/shared/ui/page-chrome';
import { server } from '@/test/setup';

import { EditToolkit } from './EditToolkit';
import { renderToolkitsRoute } from './__tests__/testRouter';
import { testTimeout } from '@/test/timeouts';
import { toolkitReads } from './__tests__/toolkitReads';

// The `github` mock schema below has no `type` field (matches every other
// fixture in this file — `getToolComponent`, `features/toolkits/lib/helpers/
// toolComponent.helpers.ts`, resolves that to `ToolCustom`'s raw-JSON
// editor, a real CodeMirror instance), so both new tests below need the
// same jsdom polyfills `YamlCodeEditor.test.tsx` (a sibling CodeMirror
// consumer) already establishes for mounting one under jsdom.
installCodeMirrorTestPolyfills();

// This file mounts the REAL edit route, whose tree fires several server reads
// before anything is on screen. The repo's own convention for a route-mounting
// vitest file (see the wave preamble) is a widened async util timeout plus a
// widened per-test timeout.
configure({ asyncUtilTimeout: testTimeout(5_000) });
vi.setConfig({ testTimeout: testTimeout(30_000) });

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

/**
 * The page names itself in the shell's title row (its crumb), not in a
 * heading of its own: the probe shows what that row would say.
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

function mockToolkitRow(overrides: Partial<Record<string, unknown>> = {}) {
  return {
    id: 'tk-1',
    type: 'github',
    name: 'My GitHub',
    description: '',
    settings: {},
    meta: {},
    created_at: '2026-01-01T00:00:00Z',
    author_id: '00000001-0000-4000-8001-000000000000',
    ...overrides,
  };
}

describe('EditToolkit', () => {
  it('fetches the real toolkit detail by id and names the page after it in the shell title row', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow()], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );
    const saveToolkit = vi.fn();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('My GitHub'));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
  });

  /*
   * CORRECTED (#149). This test used to be titled "renders the
   * Configuration/Indexes tabs, and the Indexes panel is a disclosed
   * composition-gap slot" and asserted that a `github` toolkit offers an
   * Indexes tab whose panel is an empty Box. Both halves were wrong, and it
   * was the unit-level twin of the E2E assertion corrected in
   * `e2e/journeys/mcps/mcps.oauth.spec.ts`:
   *
   *  - the baseline hides this tab entirely for a type whose schema offers no
   *    indexing tool (`apps/elitea-ui/src/pages/Toolkits/EditToolkit.jsx:
   *    210-216`), and `github` is exactly such a type — measured against the
   *    live catalogue, its `selected_tools.args_schemas` carries sixteen
   *    tools and not one `IndexesToolsEnum` member;
   *  - the panel is no longer a slot; `IndexesTab` mounts the real container.
   *
   * The replacement is strictly stronger: it pins the tab strip's exact
   * contents in BOTH directions (a type that must not offer the tab, and one
   * that must), where the old test could only ever confirm that some element
   * with that testid existed.
   */
  it('does NOT offer an Indexes tab for a toolkit type whose schema has no indexing tool', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow()], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () =>
        HttpResponse.json({ github: { properties: { selected_tools: { args_schemas: { create_issue: { type: 'object' }, search_code: { type: 'object' } } } } } }),
      ),
    );
    const saveToolkit = vi.fn();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    expect(screen.getByRole('tab', { name: 'Configuration' })).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getAllByRole('tab').map((tab) => tab.textContent)).toEqual(['Configuration']);
    });
    expect(screen.queryByTestId('edit-toolkit-indexes-tab-panel')).not.toBeInTheDocument();
  });

  it('offers the Indexes tab for a type whose schema DOES carry an index tool, and mounts a real panel', async () => {
    server.use(
      ...toolkitReads(() =>
        HttpResponse.json({ rows: [mockToolkitRow({ type: 'artifact', name: 'My Artifacts', settings: { selected_tools: ['index_data'] } })], total: 1 }),
      ),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () =>
        HttpResponse.json({ artifact: { properties: { selected_tools: { args_schemas: { index_data: { type: 'object' }, read_artifact: { type: 'object' } } } } } }),
      ),
      http.get('/api/v2/elitea_core/index_meta/prompt_lib/:projectId/:toolkitId', () => HttpResponse.json([])),
    );
    const saveToolkit = vi.fn();
    const user = userEvent.setup();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My Artifacts');
    const indexesTab = await screen.findByRole('tab', { name: 'Indexes' });

    await user.click(indexesTab);

    const panel = await screen.findByTestId('edit-toolkit-indexes-tab-panel');
    // Not merely "the panel element exists" — that is what the empty Box
    // satisfied. These two come from `IndexesList`, i.e. only from a really
    // mounted `IndexesContainer`.
    expect(await within(panel).findByRole('button', { name: 'Add index' })).toBeInTheDocument();
    expect(within(panel).getByText('Still no indexes created')).toBeInTheDocument();
  });

  /**
   * COMPOSITION ROOT — the worker-capability verdict reaches the screen.
   *
   * `services/elitea-main/internal/api/v2/toolkits/type_catalogue.go:232-240`
   * stamps `metadata.unavailable` + `unavailable_reason` on a type the worker
   * cannot import. Only the type CHOOSER read that
   * (`entities/toolkit/model/toolMenu.ts:113`, on the sibling `hidden`), which
   * stops such a type being created NEW and does nothing for the toolkits that
   * already exist — imported, seeded, or created before the capability changed.
   *
   * The fixture is deliberately the SAME index-capable `artifact` toolkit the
   * test above drives, with the verdict added and nothing else changed. So the
   * only difference between the two screens is the metadata block, and this
   * test fails the moment the verdict stops being read — which is the state
   * the whole app was in.
   */
  it('renders the server’s unavailable_reason instead of the indexes UI when the worker cannot run the type', async () => {
    server.use(
      ...toolkitReads(() =>
        HttpResponse.json({ rows: [mockToolkitRow({ type: 'artifact', name: 'My Artifacts', settings: { selected_tools: ['index_data'] } })], total: 1 }),
      ),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () =>
        HttpResponse.json({
          artifact: {
            properties: { selected_tools: { args_schemas: { index_data: { type: 'object' }, read_artifact: { type: 'object' } } } },
            metadata: { hidden: true, unavailable: true, unavailable_reason: 'the worker does not declare the toolkit class alita_sdk.tools.artifact' },
          },
        }),
      ),
      http.get('/api/v2/elitea_core/index_meta/prompt_lib/:projectId/:toolkitId', () => HttpResponse.json([])),
    );
    const user = userEvent.setup();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My Artifacts');
    await user.click(await screen.findByRole('tab', { name: 'Indexes' }));

    const panel = await screen.findByTestId('edit-toolkit-indexes-tab-panel');
    expect(await within(panel).findByTestId('indexes-unavailable')).toBeInTheDocument();
    expect(within(panel).getByText('the worker does not declare the toolkit class alita_sdk.tools.artifact')).toBeInTheDocument();
    // The two controls the previous test asserts. Their ABSENCE is the point:
    // an Index button that dispatches a run the worker has already refused is
    // the defect, not the fix.
    expect(within(panel).queryByRole('button', { name: 'Add index' })).not.toBeInTheDocument();
    expect(within(panel).queryByText('Still no indexes created')).not.toBeInTheDocument();
  });

  /**
   * COMPOSITION ROOT — a failed index_meta read is not reported as an empty
   * project.
   *
   * The 2026-09-06 production-parity walk (validation matrix row F4)
   * recorded a single HTTP failure, a 400 on a plain READ whose body named
   * the cause in a sentence written for a human, and the screen it produced
   * said "Still no indexes created". The 400 below is another sentence the
   * same handler writes.
   */
  it('surfaces the index_meta failure instead of the empty-list placeholder', async () => {
    server.use(
      ...toolkitReads(() =>
        HttpResponse.json({ rows: [mockToolkitRow({ type: 'artifact', name: 'My Artifacts', settings: { selected_tools: ['index_data'] } })], total: 1 }),
      ),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () =>
        HttpResponse.json({ artifact: { properties: { selected_tools: { args_schemas: { index_data: { type: 'object' } } } } } }),
      ),
      http.get('/api/v2/elitea_core/index_meta/prompt_lib/:projectId/:toolkitId', () =>
        HttpResponse.json({ error: 'Toolkit id is missing for toolkit 1' }, { status: 400 }),
      ),
    );
    const user = userEvent.setup();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My Artifacts');
    await user.click(await screen.findByRole('tab', { name: 'Indexes' }));

    const panel = await screen.findByTestId('edit-toolkit-indexes-tab-panel');
    expect(await within(panel).findByTestId('indexes-list-error', undefined, { timeout: 15_000 })).toBeInTheDocument();
    expect(within(panel).getByText('Toolkit id is missing for toolkit 1')).toBeInTheDocument();
    expect(within(panel).queryByText('Still no indexes created')).not.toBeInTheDocument();
  });

  /** Opens the More actions menu once the page has loaded the toolkit, and returns the row named `name`. */
  async function menuRow(user: ReturnType<typeof userEvent.setup>, name: string): Promise<HTMLElement> {
    await screen.findByText('My GitHub');
    await user.click(await screen.findByRole('button', { name: 'More actions' }));
    return screen.findByRole('menuitem', { name });
  }

  function loaded(...extra: Parameters<typeof server.use>): void {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow()], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({})),
      ...extra,
    );
  }

  const ALL_ACTIONS = [
    PERMISSIONS.applications.export,
    PERMISSIONS.toolkits.export,
    PERMISSIONS.applications.delete,
    PERMISSIONS.toolkits.delete,
    PERMISSIONS.toolkits.fork,
  ];

  // #4978: Export, Fork, Copy link, Pin and Delete are rows of ONE menu. The
  // page has no separate Export or Delete button any more: an action has one place.
  it('puts Export, Fork, Copy link, Pin and Delete in the More actions menu, and no separate Export or Delete button', async () => {
    loaded(getPermissionListMockHandler(ALL_ACTIONS.map((name) => ({ name, enabled: true }))));
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await menuRow(user, 'Export');
    expect(screen.getAllByRole('menuitem').map((row) => row.textContent)).toEqual(['Export', 'Fork', 'Copy link', 'Pin', 'Delete']);
    expect(screen.queryByLabelText('export toolkit')).not.toBeInTheDocument();
    expect(screen.queryByLabelText('delete entity')).not.toBeInTheDocument();
  });

  /**
   * Regression: R2. The earlier app disables Export and Delete unless the
   * caller holds BOTH the `applications.*` AND the `toolkits.*` permission for
   * the action. A caller without them sees the row, greyed out; Fork is offered
   * only to a caller who holds the fork permission.
   */
  it('enables Export and Delete when the caller holds every required permission', async () => {
    loaded(getPermissionListMockHandler(ALL_ACTIONS.map((name) => ({ name, enabled: true }))));
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await waitFor(async () => expect(await menuRow(user, 'Export')).not.toHaveAttribute('aria-disabled', 'true'));
    expect(screen.getByRole('menuitem', { name: 'Delete' })).not.toHaveAttribute('aria-disabled', 'true');
  });

  it('disables Export when the caller is missing the toolkits.export permission (holds applications.export only)', async () => {
    loaded(
      getPermissionListMockHandler([
        { name: PERMISSIONS.applications.export, enabled: true },
        { name: PERMISSIONS.applications.delete, enabled: true },
        { name: PERMISSIONS.toolkits.delete, enabled: true },
      ]),
    );
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    expect(await menuRow(user, 'Export')).toHaveAttribute('aria-disabled', 'true');
    await waitFor(() => expect(screen.getByRole('menuitem', { name: 'Delete' })).not.toHaveAttribute('aria-disabled', 'true'));
  });

  it('disables Delete when the caller is missing the applications.delete permission (holds toolkits.delete only)', async () => {
    loaded(
      getPermissionListMockHandler([
        { name: PERMISSIONS.applications.export, enabled: true },
        { name: PERMISSIONS.toolkits.export, enabled: true },
        { name: PERMISSIONS.toolkits.delete, enabled: true },
      ]),
    );
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    expect(await menuRow(user, 'Delete')).toHaveAttribute('aria-disabled', 'true');
    await waitFor(() => expect(screen.getByRole('menuitem', { name: 'Export' })).not.toHaveAttribute('aria-disabled', 'true'));
  });

  it('disables Export and Delete, and offers no Fork, when the caller holds no relevant permissions at all', async () => {
    loaded(getPermissionListMockHandler([]));
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    expect(await menuRow(user, 'Export')).toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByRole('menuitem', { name: 'Delete' })).toHaveAttribute('aria-disabled', 'true');
    expect(screen.queryByRole('menuitem', { name: 'Fork' })).not.toBeInTheDocument();
  });

  // The fork permission decides whether Fork is offered; the dialog itself is
  // the one every page shares, and its requests are covered in
  // features/agent-lifecycle/__tests__/forkStandalone.test.tsx.
  it('opens the Fork dialog from the menu for a caller who may fork', async () => {
    loaded(
      getPermissionListMockHandler(ALL_ACTIONS.map((name) => ({ name, enabled: true }))),
      http.get('/api/v2/elitea_core/export_toolkit/prompt_lib/:projectId/:id', () => HttpResponse.json({ name: 'My GitHub', type: 'github', settings: {} })),
    );
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await user.click(await menuRow(user, 'Fork'));
    expect(await screen.findByTestId('fork-credentials-note')).toBeInTheDocument();
  });

  it('pins the toolkit to the top from the menu', async () => {
    let pinned: unknown;
    loaded(
      getPermissionListMockHandler(ALL_ACTIONS.map((name) => ({ name, enabled: true }))),
      http.put('/api/v2/elitea_core/entity_pins/prompt_lib/:projectId/:kind/:entityId', async ({ request }) => {
        pinned = await request.json().catch(() => request.url);
        return HttpResponse.json({});
      }),
    );
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await user.click(await menuRow(user, 'Pin'));
    await waitFor(() => expect(pinned).toBeDefined());
  });

  /**
   * Regression: R3. Before this fix, `ToolkitsControls` (the kebab dropdown
   * the baseline's `EditToolkit.jsx` renders next to Export/Delete) was
   * fully built, tested, and exported from `features/toolkits`, but
   * imported nowhere in the app — a project-wide grep for `<ToolkitsControls`
   * found no call sites outside its own definition/test files. These two
   * tests would both have failed pre-fix: no "More actions" trigger existed
   * anywhere in the rendered page at all.
   */
  it('renders the ToolkitsControls kebab dropdown, the one place of the page actions', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow()], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({})),
    );
    const saveToolkit = vi.fn();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    expect(screen.getByRole('button', { name: 'More actions' })).toBeInTheDocument();
  });

  // #2148: the copied link must name the project, or it opens the toolkit in
  // whichever project the reader has selected.
  it('copies a link that names the project to the clipboard via the kebab\'s real Copy Link item', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow()], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({})),
    );
    const saveToolkit = vi.fn();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    window.history.pushState({}, '', '/toolkits/latest/tk-1');

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    fireEvent.click(screen.getByRole('button', { name: 'More actions' }));
    fireEvent.click(await screen.findByText('Copy link'));

    await waitFor(() => expect(writeText).toHaveBeenCalledWith(`${window.location.origin}/proj-1/toolkits/latest/tk-1`));

    // `ControlsDropdown`'s own `handleLeafActivate` closes the menu right
    // after firing `onClick` — the "Copied!" label swap is only visible on
    // the NEXT open.
    fireEvent.click(screen.getByRole('button', { name: 'More actions' }));
    expect(await screen.findByText('Copied!')).toBeInTheDocument();
  });

  it('falls back to "Edit Toolkit" (or "Edit MCP") while the detail is loading / unresolved', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [], total: 0 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({})),
    );
    const saveToolkit = vi.fn();

    renderToolkitsRoute(withShell(<EditToolkit isMCP deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await waitFor(() => expect(screen.getByTestId('crumbs')).toHaveTextContent('Edit MCP'));
  });

  /**
   * `github`'s mock toolkit-type schema below (like every other fixture in
   * this file) has no `type` field, so `getToolComponent` (`features/
   * toolkits/lib/helpers/toolComponent.helpers.ts`) resolves `ToolCustom`
   * (its raw-JSON `CodeMirror` editor) rather than `ToolBase` — `ToolBase`
   * itself is never reached this way, so its own `NameDescriptionInput`
   * slot never renders. `ToolCustom`'s serialized JSON
   * (`buildInitialJson`, `ToolCustom.tsx:84-89`) reads `editToolDetail.
   * description` DIRECTLY — the exact same field `toEditDetail` (`../
   * EditToolkit.tsx`) now seeds — so its presence/absence in the rendered
   * JSON is an equally real, equally direct proof of this fix (before the
   * fix, `description` was `undefined` on `editToolDetail`, and
   * `JSON.stringify` omits `undefined`-valued keys outright — the
   * `"description"` key wouldn't appear in the DOM at all).
   */
  function getCodeMirrorContent(container: HTMLElement): HTMLElement {
    const content = container.querySelector('.cm-content');
    if (!(content instanceof HTMLElement)) throw new Error('CodeMirror content element not found');
    return content;
  }

  it('seeds the Description field from the fetched toolkit detail', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow({ description: 'REAL SAVED DESCRIPTION' })], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );
    const saveToolkit = vi.fn();

    const { container } = renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    await waitFor(() => expect(getCodeMirrorContent(container)).toHaveTextContent('REAL SAVED DESCRIPTION'));
  });

  it('passes an edited description through to deps.saveToolkit when the page’s own Save is pressed', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow({ description: 'REAL SAVED DESCRIPTION' })], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1', type: 'github', name: 'My GitHub' });
    const user = userEvent.setup();

    const { container } = renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    const content = getCodeMirrorContent(container);
    await waitFor(() => expect(content).toHaveTextContent('REAL SAVED DESCRIPTION'));

    // Replace the whole JSON document with the same shape but an edited
    // `description` — `ToolCustom`'s own parse effect (`ToolCustom.tsx:
    // 246-258`) round-trips every parsed field, including `description`,
    // back up through `editField`/`setEditToolDetail` on every valid-JSON
    // edit. A single `paste` (not per-keystroke `type`) — CM6's
    // `closeBrackets` extension auto-inserts a matching `}`/`"` per
    // keystroke, which corrupts a character-by-character JSON retype
    // (confirmed live: it left a stray extra `}` in the document).
    const newJson = '{"name":"My GitHub","description":"UPDATED DESCRIPTION","settings":{},"type":"github"}';

    await user.click(content);
    await user.keyboard('{Control>}a{/Control}');
    await user.paste(newJson);
    await waitFor(() => expect(content).toHaveTextContent('UPDATED DESCRIPTION'));

    // THE PAGE'S OWN CONTROL, not a synthesised event. This assertion used
    // to emit `ToolEvents.ToolkitsUpdateToolkit` by hand, because there was
    // no Save control on this route at all and the listener in
    // `ToolkitsOperationButtons` had no emitter anywhere in the app. The
    // header now emits it (`lib/useToolkitSaveControls.ts`), so the whole
    // path — click, validation guard, `ToolkitForm.onSave`,
    // `ConfigurationTab`'s payload build, the injected mutation — runs for
    // real here.
    //
    // The button is clicked only once it reports itself available: the
    // edited description reaches the form's own values through
    // `ToolCustom`'s parse effect, one or more passive-effect cycles after
    // CodeMirror already shows the new text, and the dirty flag is set by
    // the same update. Waiting for the enabled control is therefore waiting
    // for the edit to have landed, not a sleep.
    const saveButton = screen.getByTestId('toolkit-save-button');
    await waitFor(() => expect(saveButton).toBeEnabled());
    await user.click(saveButton);

    await waitFor(() => {
      expect(saveToolkit.mock.calls.at(-1)?.[0]).toMatchObject({ projectId: 'proj-1', toolId: 'tk-1', type: 'github', description: 'UPDATED DESCRIPTION' });
    });
  });

  /*
   * #3953. Discard reset `editToolDetail`, which reverts the Form view, but
   * Raw Json seeds its editor text once, on mount, so the discarded edit
   * stayed on screen there. The page now remounts the form's view on
   * Discard. The control is also named Discard, as in v1.
   */
  it('issue 3953: Discard reverts the Raw Json view to the saved toolkit', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow({ description: 'SAVED DESCRIPTION' })], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );
    const user = userEvent.setup();

    const { container } = renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    await waitFor(() => expect(getCodeMirrorContent(container)).toHaveTextContent('SAVED DESCRIPTION'));

    await user.click(getCodeMirrorContent(container));
    await user.keyboard('{Control>}a{/Control}');
    await user.paste('{"name":"My GitHub-ZZ","description":"SAVED DESCRIPTION","settings":{},"type":"github"}');
    await waitFor(() => expect(getCodeMirrorContent(container)).toHaveTextContent('My GitHub-ZZ'));

    const discard = screen.getByTestId('toolkit-cancel-button');
    expect(discard).toHaveTextContent('Discard');
    await waitFor(() => expect(discard).toBeEnabled());
    await user.click(discard);
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Discard' }));

    // The editor is a new instance after the remount: read it again.
    await waitFor(() => expect(getCodeMirrorContent(container)).not.toHaveTextContent('-ZZ'));
    expect(getCodeMirrorContent(container)).toHaveTextContent('My GitHub');
    expect(getCodeMirrorContent(container)).toHaveTextContent('SAVED DESCRIPTION');
  });

  /*
   * elitea_issues: 5722 — PRODUCT GAP. `useToolkitSaveControls.onSaveSuccess`
   * takes no argument and only clears the dirty flag (`onSaved()`); nothing
   * on this screen re-fetches or invalidates the `useListToolkitInstances`
   * query `useToolkitDetail` reads `detail` from (`features/toolkits/api/
   * toolkits.ts`'s `useToolkitEdit` is a raw `updateToolkit` PUT, not a
   * query-client mutation with an `onSuccess` invalidation). So after a
   * successful Save, `detail` STILL holds the pre-save server row, and
   * `handleDiscarded`'s `toEditDetail(detail)` snapshot reverts to it —
   * exactly the legacy bug: a second, still-unsaved edit made after a
   * successful Save is not the only thing Discard throws away, the FIRST
   * (already-saved) edit is lost from the screen too, until a manual reload.
   */
  it.fails('elitea_issues 5722: Discard after a successful Save should keep the saved edit, only undoing the edit made after it', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow({ description: 'ORIGINAL DESCRIPTION' })], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1', type: 'github', name: 'My GitHub', description: 'SAVED DESCRIPTION' });
    const user = userEvent.setup();

    const { container } = renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    const content = getCodeMirrorContent(container);
    await waitFor(() => expect(content).toHaveTextContent('ORIGINAL DESCRIPTION'));

    // First edit, saved successfully.
    await user.click(content);
    await user.keyboard('{Control>}a{/Control}');
    await user.paste('{"name":"My GitHub","description":"SAVED DESCRIPTION","settings":{},"type":"github"}');
    const saveButton = screen.getByTestId('toolkit-save-button');
    await waitFor(() => expect(saveButton).toBeEnabled());
    await user.click(saveButton);
    await waitFor(() => expect(saveToolkit).toHaveBeenCalledTimes(1));

    // Second edit, made after the first save succeeded — this one is
    // discarded on purpose.
    await user.click(content);
    await user.keyboard('{Control>}a{/Control}');
    await user.paste('{"name":"My GitHub","description":"SECOND UNSAVED EDIT","settings":{},"type":"github"}');
    await waitFor(() => expect(content).toHaveTextContent('SECOND UNSAVED EDIT'));

    await user.click(screen.getByTestId('toolkit-cancel-button'));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Discard' }));

    // Expected: the first save's own value survives. Actual: the screen
    // reverts all the way back to the row this page fetched before either
    // edit — the same content it started with.
    await waitFor(() => expect(content).toHaveTextContent('SAVED DESCRIPTION'));
    expect(content).not.toHaveTextContent('ORIGINAL DESCRIPTION');
  });

  /*
   * ── THE SAVE CONTROL ITSELF ────────────────────────────────────────────
   *
   * Measured before this change: `/app/toolkits/all/{id}` had NO save
   * affordance. `ToolkitsOperationButtons` renders only its two dialogs, and
   * the update path behind it listens for an event nothing emitted, so a
   * saved toolkit could not be edited from its own page. These pin the
   * control's two gates — dirty, and the credential check — on the real
   * route.
   */
  it('offers a Save control that is refused until the toolkit is actually edited', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow()], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1' });
    const user = userEvent.setup();

    const { container } = renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    const saveButton = await screen.findByTestId('toolkit-save-button');
    // Nothing has been changed, so there is nothing to save — and the
    // control says so rather than issuing a no-op write.
    expect(saveButton).toBeDisabled();
    expect(screen.queryByTestId('toolkit-save-credential-warning')).not.toBeInTheDocument();

    const content = getCodeMirrorContent(container);
    await user.click(content);
    await user.keyboard('{Control>}a{/Control}');
    await user.paste('{"name":"My GitHub","description":"EDITED","settings":{},"type":"github"}');

    await waitFor(() => expect(saveButton).toBeEnabled());
    expect(saveToolkit).not.toHaveBeenCalled();
  });
});

/*
 * ── THE CREDENTIAL GATE ON SAVE ─────────────────────────────────────────────
 *
 * The legacy screen refused a save whose selected credential had failed its
 * connection check, and said why. Restoring it needs one distinction the
 * status alone cannot make: the stored check answers `auth_failed` /
 * `unreachable` when it reached a verdict ABOUT THE CREDENTIAL, and answers a
 * bare refusal with NO reason when the deployment cannot run the check at all
 * ("Connection checking is not available right now." —
 * `internal/api/v2/configurations/stored_check.go`, which needs a resolver
 * this build composes only under `ELITEA_CONFIGURATIONS_ENABLED`, and the e2e
 * stack does not set it). Both are `success: false`, and a gate keyed on that
 * would refuse every save on every stack that cannot probe — the whole e2e
 * stack included. These two tests are the pair that tells them apart.
 *
 * The served schema is the one PR #352 makes the catalogue serve: a `$defs`
 * entry with `metadata.section`, and a property that `$ref`s it. That
 * reference is what makes the field a credential picker at all — see
 * `__tests__/credentialPickerWiring.test.tsx`.
 */
const CREDENTIAL_TYPE_SCHEMA = {
  title: 'github',
  type: 'object',
  metadata: { label: 'GitHub' },
  $defs: { github: { type: 'object', metadata: { section: 'credentials', type: 'github' } } },
  properties: {
    github_configuration: { $ref: '#/$defs/github', configuration_types: ['github'] },
    selected_tools: { args_schemas: { search_code: { type: 'object' } } },
  },
};

const SAVED_CREDENTIAL = {
  id: 'cfg-1',
  type: 'github',
  elitea_title: 'ci-bot',
  label: 'CI Bot Token',
  project_id: 'proj-1',
  section: 'credentials',
  data: { base_url: 'https://api.github.com' },
};

/** Serves the credential-bearing toolkit and the batch stored-check answer under test. */
function mockCredentialEndpoints(storedCheckRows: readonly Record<string, unknown>[]): void {
  server.use(
    ...toolkitReads(() =>
      HttpResponse.json({
        // The toolkit REFERENCES the credential, so the picker starts with it
        // selected and the gate has a row to be about.
        rows: [mockToolkitRow({ settings: { github_configuration: { elitea_title: 'ci-bot', private: false }, selected_tools: [] } })],
        total: 1,
      }),
    ),
    http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: CREDENTIAL_TYPE_SCHEMA })),
    http.get('/api/v2/configurations/configurations/:projectId', () =>
      HttpResponse.json({ items: [SAVED_CREDENTIAL], total: 1, limit: 500, offset: 0, shared: { items: [], total: 0 } }),
    ),
    http.get('/api/v2/configurations/available/', () => HttpResponse.json([])),
    http.post('/api/v2/configurations/check_stored_connections/:projectId', () => HttpResponse.json([...storedCheckRows])),
    http.get('/api/v2/configurations/models/:projectId', () => HttpResponse.json({ items: [], total: 0 })),
  );
}

/** Makes the form dirty through a real field, so the dirty gate cannot be what the assertions below are reading. */
async function editToolkitName(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  const nameField = await screen.findByRole('textbox', { name: /Toolkit Name/i });
  await user.type(nameField, ' edited');
}

describe('EditToolkit credential warning on the stored credential check', () => {
  it('warns, with the reason stated, but still saves when the selected credential’s check came back auth_failed', async () => {
    mockCredentialEndpoints([
      { id: 'cfg-1', success: false, reason: 'auth_failed', message: 'Authentication failed. The provider rejected this credential.' },
    ]);
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1' });
    const user = userEvent.setup();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    await editToolkitName(user);

    const warning = await screen.findByTestId('toolkit-save-credential-warning');
    expect(warning).toHaveTextContent('did not pass its connection check');
    expect(warning).toHaveTextContent('You can still save this toolkit');
    // The SERVER's own words, not only the app's headline.
    expect(warning).toHaveTextContent('Authentication failed. The provider rejected this credential.');

    // #2143: a verdict is a warning, never a block.
    const saveButton = screen.getByTestId('toolkit-save-button');
    expect(saveButton).toBeEnabled();
    expect(saveButton).toHaveAttribute('aria-describedby', warning.id);

    await user.click(saveButton);
    await waitFor(() => expect(saveToolkit).toHaveBeenCalledTimes(1));
  });

  // #3777: an over-limit name turns Save off (it used to stay lit and a click sent nothing).
  it('turns Save off while the name is over 128 characters', async () => {
    mockCredentialEndpoints([]);
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1' });
    const user = userEvent.setup();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    await editToolkitName(user);
    const saveButton = screen.getByTestId('toolkit-save-button');
    await waitFor(() => expect(saveButton).toBeEnabled());

    await user.click(screen.getByRole('textbox', { name: /Toolkit Name/i }));
    await user.paste('n'.repeat(130));
    await waitFor(() => expect(saveButton).toBeDisabled());
    expect(saveToolkit).not.toHaveBeenCalled();
  });

  it.each([
    ['unreachable', 'Could not reach the provider with this credential.'],
    ['unsupported_type', 'Checking connection is not supported yet for configuration type github'],
  ])('neither warns nor blocks Save on a %s check answer', async (reason, message) => {
    mockCredentialEndpoints([{ id: 'cfg-1', success: false, reason, message }]);
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1' });
    const user = userEvent.setup();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    await editToolkitName(user);

    const saveButton = screen.getByTestId('toolkit-save-button');
    await waitFor(() => expect(saveButton).toBeEnabled());
    expect(screen.queryByTestId('toolkit-save-credential-warning')).not.toBeInTheDocument();

    await user.click(saveButton);
    await waitFor(() => expect(saveToolkit).toHaveBeenCalledTimes(1));
  });

  it('keeps Save available when the check itself is unavailable (a refusal carrying no reason)', async () => {
    // What this build's own stack answers when the stored-configuration
    // resolver is not composed. It is `success: false` and it is NOT evidence
    // about the credential, so it must not cost the user their edit.
    mockCredentialEndpoints([{ id: 'cfg-1', success: false, message: 'Connection checking is not available right now.' }]);
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1' });
    const user = userEvent.setup();

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await screen.findByText('My GitHub');
    await editToolkitName(user);

    const saveButton = screen.getByTestId('toolkit-save-button');
    await waitFor(() => expect(saveButton).toBeEnabled());
    expect(screen.queryByTestId('toolkit-save-credential-warning')).not.toBeInTheDocument();

    await user.click(saveButton);
    await waitFor(() => expect(saveToolkit).toHaveBeenCalledTimes(1));
    expect(saveToolkit.mock.calls[0]?.[0]).toMatchObject({ projectId: 'proj-1', toolId: 'tk-1', type: 'github' });
  });
});

/** #4236: an MCP saved before a setting existed could not be saved again. */
describe('EditToolkit on an MCP that has no value for a newer setting', () => {
  const properties = {
    url: { type: 'string', title: 'URL' },
    max_tool_description_length: { type: 'integer', title: 'Max Tool Description Length', default: 0, minimum: 0 },
  };

  it('shows the default and saves an edit; a Save that is blocked says so', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow({ type: 'mcp', name: 'Old MCP', settings: { url: 'https://mcp.example.test' } })], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () =>
        HttpResponse.json({ mcp: { type: 'object', title: 'mcp', required: ['url'], properties, metadata: { label: 'Remote MCP' } } }),
      ),
    );
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1' });
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit isMCP deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    const limit = await screen.findByRole('textbox', { name: /Max Tool Description Length/i });
    expect(limit).toHaveValue('0');
    expect(screen.queryByText('Field is required')).not.toBeInTheDocument();
    expect(screen.getByTestId('toolkit-save-button')).toBeDisabled();

    await user.clear(limit);
    await user.click(screen.getByTestId('toolkit-save-button'));
    expect(await screen.findByText(/The toolkit was not saved: some fields are not valid/)).toBeInTheDocument();
    expect(saveToolkit).not.toHaveBeenCalled();

    await user.type(limit, '240');
    await waitFor(() => expect(screen.queryByText(/some fields are not valid/)).not.toBeInTheDocument());
    await user.click(screen.getByTestId('toolkit-save-button'));
    await waitFor(() => expect(saveToolkit).toHaveBeenCalledTimes(1));
  });

  it('saves an edit of another field while the newer setting is not stored', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow({ type: 'mcp', name: 'Old MCP', settings: { url: 'https://mcp.example.test' } })], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () =>
        HttpResponse.json({ mcp: { type: 'object', title: 'mcp', required: ['url'], properties, metadata: { label: 'Remote MCP' } } }),
      ),
    );
    const saveToolkit = vi.fn().mockResolvedValue({ id: 'tk-1' });
    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit isMCP deps={{ saveToolkit }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    await user.type(await screen.findByRole('textbox', { name: /^URL/i }), '/v2');
    const saveButton = screen.getByTestId('toolkit-save-button');
    await waitFor(() => expect(saveButton).toBeEnabled());
    await user.click(saveButton);
    await waitFor(() => expect(saveToolkit).toHaveBeenCalledTimes(1));
    expect(saveToolkit.mock.calls[0]?.[0]).toMatchObject({ settings: { url: 'https://mcp.example.test/v2' } });
  });
});

describe('EditToolkit test pane', () => {
  /*
   * The COMPOSITION ROOT of the Test-settings pane.
   *
   * `pages/toolkits/lib/configurationTabSlots.tsx` used to supply
   * `renderTestPane` as an empty `<Box data-testid="edit-toolkit-test-pane-
   * slot" />`, and every unit test of the pieces passed while the right-hand
   * half of this screen rendered nothing at all — the "unit suite blind to the
   * composition root" shape this repository keeps meeting. So the assertion is
   * made HERE, on the real route: pick a tool, fill it, press Run, and read
   * what came back off the real REST call.
   */
  it('mounts a working Test settings pane on the real edit route: pick a tool, fill it, Run, read the result', async () => {
    let seen: unknown;
    server.use(
      ...toolkitReads(() =>
        HttpResponse.json({ rows: [mockToolkitRow({ settings: { selected_tools: ['list_branches_in_repo'] } })], total: 1 }),
      ),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () =>
        HttpResponse.json({
          github: {
            properties: {
              selected_tools: {
                args_schemas: {
                  list_branches_in_repo: { type: 'object', properties: { repository: { type: 'string', title: 'Repository' } }, required: ['repository'] },
                },
              },
            },
          },
        }),
      ),
      http.post('/api/v2/elitea_core/test_tool/prompt_lib/:projectId/:toolkitId', async ({ request, params }) => {
        seen = { body: await request.json(), params };
        return HttpResponse.json({ ok: true, result: { branches: ['main'] }, truncated: false });
      }),
    );

    const user = userEvent.setup();
    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    const pane = await screen.findByTestId('edit-toolkit-test-pane-slot');
    // It is no longer an empty Box: the panel is inside it.
    const picker = await within(pane).findByRole('combobox');
    await user.click(picker);
    await user.click(await screen.findByRole('option', { name: /list branches in repo/i }));

    await user.type(await within(pane).findByLabelText(/repository/i), 'octo/repo');
    await user.click(within(pane).getByRole('button', { name: /run tool/i }));

    await waitFor(() => {
      expect(screen.getByTestId('test-tool-result')).toHaveAttribute('data-status', 'ok');
    });
    // The route's own ids reached the request — the page, not the pane, is what
    // resolves the project and the toolkit.
    expect(seen).toEqual({
      body: { request_id: expect.any(String) as unknown, tool_name: 'list_branches_in_repo', tool_params: { repository: 'octo/repo' } },
      params: { projectId: 'proj-1', toolkitId: 'tk-1' },
    });
    expect(screen.getByTestId('test-tool-result-payload')).toHaveTextContent('main');
  });
});

/*
 * elitea_issues: #6081 — switching projects while on a toolkit/MCP detail
 * page must return to that entity's list, not keep rendering the old
 * project's route with an id the new project's list doesn't have.
 */
describe('EditToolkit resets to the list when the id is not in this project', () => {
  it('elitea_issues 6081: redirects to the toolkits list once the project\'s own list has loaded and the id is absent', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow({ id: 'tk-other' })], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-2' });

    // proj-2's own list came back and does not contain tk-1: the page must
    // navigate away rather than sit on a permanently blank detail view.
    expect(await screen.findByTestId('toolkits-list-route')).toBeInTheDocument();
  });

  it('elitea_issues 6081: does not redirect while the list is still loading, only once it has actually resolved', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow()], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );

    renderToolkitsRoute(withShell(<EditToolkit deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-1' });

    // The matching row loads normally — no redirect, the real detail renders.
    await screen.findByText('My GitHub');
    expect(screen.queryByTestId('toolkits-list-route')).not.toBeInTheDocument();
  });

  it('elitea_issues 6081: MCP mode redirects to the MCP list, not the toolkits list', async () => {
    server.use(
      ...toolkitReads(() => HttpResponse.json({ rows: [mockToolkitRow({ id: 'tk-other' })], total: 1 })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    );

    renderToolkitsRoute(withShell(<EditToolkit isMCP deps={{ saveToolkit: vi.fn() }} />), '/toolkits/latest/tk-1', { projectId: 'proj-2' });

    expect(await screen.findByTestId('mcps-list-route')).toBeInTheDocument();
  });
});
