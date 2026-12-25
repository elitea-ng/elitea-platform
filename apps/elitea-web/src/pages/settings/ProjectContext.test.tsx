/**
 * Composition root for Settings › Project Context (issue 841).
 *
 * The page is `@ts-nocheck`, so the type checker says nothing about it, and
 * it had no test of its own. These cover the parity gaps this change closes,
 * each measured against the reference:
 *
 *  - the enable toggle SAVES (`ProjectContextSavedView.jsx:30-40`); it only
 *    set local state here, so switching the context off and leaving the tab
 *    left it on;
 *  - an over-long markdown import is REPORTED
 *    (`ProjectContextEditor.jsx:127-146`); it wrote to the console here, so
 *    the import silently did nothing;
 *  - the AI control is called "Build with AI" on both screens
 *    (`GenerateProjectContextButton.jsx:14`); the editor toolbar called it
 *    "Generate with AI";
 *  - the editor can copy the context out (the reference has it in the
 *    toolbar and again in the saved view's menu); this port had neither.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, configure, fireEvent, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { ProjectContext as ProjectContextResponse } from '@/shared/api/generated/model/projectContext.zod';
import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { server } from '@/test/setup';

import { ProjectContext } from './ProjectContext';
import { testTimeout } from '@/test/timeouts';

configure({ asyncUtilTimeout: testTimeout(5_000) });
vi.setConfig({ testTimeout: testTimeout(30_000) });

const BASE = '/api/v2';
const CONTEXT_PATH = `${BASE}/elitea_core/project_context/prompt_lib/:projectId/project-context`;
const PERMISSIONS_PATH = `${BASE}/auth/permissions/prompt_lib/:projectId`;
const MAX_CHARS = 2500;

function mount(overrides: { canView?: boolean; canEdit?: boolean } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return renderWithTheme(
    <QueryClientProvider client={client}>
      <ProjectContext
        projectId={'00000007-0000-4000-8001-000000000000'}
        projectName="Demo"
        canView={overrides.canView ?? true}
        canEdit={overrides.canEdit ?? true}
      />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  // `GenerateProjectContextButton` reads the permission set itself; the
  // page's own `canEdit` prop does not reach it.
  server.use(
    http.get(PERMISSIONS_PATH, () =>
      HttpResponse.json([
        { name: 'models.project_context.view', enabled: true },
        { name: 'models.project_context.edit', enabled: true },
      ]),
    ),
  );
  // The AI draft control hides itself on a deployment that does not serve
  // `generate_project_context_draft`; the reference gates it on permission
  // only. This build serves it, so the toolbar shows the control.
  setBackendCapabilityForTests('aiGeneration', true);
});

afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

describe('Settings › Project Context', () => {
  it('saves the enable toggle immediately, sending the SAVED content', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.get(CONTEXT_PATH, () => HttpResponse.json({ content: 'Stored background', enabled: true })),
      http.put(CONTEXT_PATH, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({ content: 'Stored background', enabled: false });
      }),
    );

    mount();
    const user = userEvent.setup();

    const toggle = await screen.findByRole('switch');
    await user.click(toggle);

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({ content: 'Stored background', enabled: false });
  });

  it('puts the toggle back and reports the failure when the save is refused', async () => {
    server.use(
      http.get(CONTEXT_PATH, () => HttpResponse.json({ content: 'Stored background', enabled: true })),
      http.put(CONTEXT_PATH, () => HttpResponse.json({ error: 'nope' }, { status: 500 })),
    );

    mount();
    const user = userEvent.setup();

    const toggle = await screen.findByRole('switch');
    await user.click(toggle);

    expect(await screen.findByText('Failed to save Project Context')).toBeInTheDocument();
    await waitFor(() => expect(toggle).toBeChecked());
  });

  it('names the AI control "Build with AI" in the editor toolbar and offers a copy control', async () => {
    server.use(http.get(CONTEXT_PATH, () => HttpResponse.json({ content: 'Stored background', enabled: true })));

    mount();

    expect(await screen.findByTestId('project-context-generate-with-ai-button')).toBeInTheDocument();
    // One name for one control. The empty state already said "Build with
    // AI"; the editor toolbar said "Generate with AI".
    expect(screen.getByText('Build with AI')).toBeInTheDocument();
    expect(screen.queryByText('Generate with AI')).toBeNull();
    expect(screen.getByTestId('project-context-copy-button')).toBeEnabled();
    expect(screen.getByTestId('project-context-save-button')).toBeInTheDocument();
  });

  it('shows the empty state, and its own Build with AI control, when nothing is saved', async () => {
    server.use(http.get(CONTEXT_PATH, () => HttpResponse.json({ content: '', enabled: true })));

    mount();

    expect(await screen.findByTestId('project-context-empty-state')).toBeInTheDocument();
    expect(screen.getByTestId('project-context-build-with-ai-button')).toBeInTheDocument();
  });

  /*
   * ── viewer coverage (issue #940 D4, onetest ELITEA-0941) ──────────────────
   *
   * The real backend can never produce a project WITH saved content on this
   * app's own E2E stack — `PJC-PERSIST` (`e2e/journeys/settings/settings.
   * project-context.spec.ts`'s header) documents that `UpdateProjectContext`
   * never durably writes, for any persona — so the two states below (a
   * project without saved content = `canView=false`'s early return, and a
   * project WITH saved content as a viewer would see it) can only be proven
   * here, against a mocked response, rather than end-to-end.
   */

  it('canView=false: shows the permission-denied banner and nothing else', async () => {
    server.use(http.get(CONTEXT_PATH, () => HttpResponse.json({ content: 'Stored background', enabled: true })));

    mount({ canView: false, canEdit: false });

    expect(await screen.findByText('You do not have permission to view this setting.')).toBeInTheDocument();
    expect(screen.queryByTestId('project-context-body')).not.toBeInTheDocument();
    expect(screen.queryByTestId('project-context-empty-state')).not.toBeInTheDocument();
  });

  it('canEdit=false (a viewer) sees a read-only editor with no Save/Upload and a disabled toggle, on saved content', async () => {
    server.use(http.get(CONTEXT_PATH, () => HttpResponse.json({ content: 'Stored background', enabled: true })));

    mount({ canView: true, canEdit: false });

    expect(await screen.findByTestId('project-context-body')).toBeInTheDocument();
    expect(screen.getByText("You don't have permission to edit this setting.")).toBeInTheDocument();

    // The editor field itself is present and shows the saved content, but is
    // NOT editable.
    const editor = screen.getByRole('textbox');
    expect(editor).toHaveAttribute('aria-readonly', 'true');
    expect(editor).toHaveTextContent('Stored background');

    // No active Save/Upload — both disabled, matching ELITEA-0941's "no
    // active Save or Upload button visible for Viewer".
    expect(screen.getByTestId('project-context-save-button')).toBeDisabled();
    expect(screen.getByTestId('project-context-discard-button')).toBeDisabled();

    // The Enable toggle is present but disabled, not hidden.
    expect(screen.getByRole('switch')).toBeDisabled();
  });

  it('PRODUCT GAP (ELITEA-0941): a viewer cannot reach Preview mode at all — the whole toolbar is hidden, not merely its edit controls', async () => {
    server.use(http.get(CONTEXT_PATH, () => HttpResponse.json({ content: 'Stored background', enabled: true })));

    mount({ canView: true, canEdit: false });

    await screen.findByTestId('project-context-body');

    // `deriveShowFlags` (`ProjectContext.tsx`) computes
    // `showEditorControls: enabled && canEdit` — with NO separate "viewer may
    // still switch to Preview" case. `EditorSection` gates its ENTIRE
    // toolbar — Generate/Import/Copy AND the Edit/Preview mode tabs — behind
    // that one flag, so a viewer has no control that could ever select
    // Preview mode: the case's own expectation ("Preview button is visible
    // and clickable for Viewer") does not hold on this port. This is
    // independent of PJC-PERSIST (the persistence bug): even WITH saved
    // content in front of a viewer, as this test proves, Preview is
    // unreachable.
    expect(screen.queryByRole('tab', { name: 'Preview mode' })).not.toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Edit mode' })).not.toBeInTheDocument();
  });

  /*
   * ── regression guard: toggle's background refetch vs. an unsaved edit ────
   *
   * CI-only failure on `PJC06` (e2e/journeys/settings/settings.project-
   * context.spec.ts, a fresh scratch project — no saved row, so the server's
   * `content` starts at ""): type content, toggle off, expect the "Project
   * Context is turned off" banner (`!enabled && content.trim()`) — passed
   * locally, failed on both engines in CI. `handleToggle` saves the toggle
   * immediately but sends the SAVED content, not the editor's buffer, so its
   * own `invalidateQueries` refetch resolves with the server's untouched ""
   * content. The mount effect that syncs `content`/`enabled` from that query
   * had no `isDirty` guard, so whenever the refetch landed — reliably, given
   * enough wall-clock time; a slower CI container just made it land inside
   * the test's own 5s assertion window — it reset the typed-but-unsaved
   * content back to "", which also flipped the banner's `content.trim()`
   * half back to false right after it had just gone true. A routed response
   * logger against the real E2E stack showed exactly this sequence: GET "" →
   * PUT enabled:true → GET "" → PUT enabled:false → GET "", the last GET
   * landing squarely inside the banner assertion and erasing the typed text.
   * This test reproduces the same race at the unit level with a real
   * (non-mocked) React Query refetch cycle, waiting for the char counter —
   * driven by the PARENT's `content` state, not CodeMirror's own document —
   * exactly as the E2E journey's `editorContentCommitted` does, so the edit
   * is provably committed before the toggle races it.
   */
  /**
   * #889 (ELITEA-0940): Import is a MARKDOWN import, and nothing but the
   * native file dialog's `accept` hint enforced that.
   *
   * `handleFileUpload` read whatever `File` reached the hidden input and
   * checked only its LENGTH, so a `.txt` — reachable by switching the OS
   * dialog to "All files", by drag-and-drop, or by automation, none of which
   * the `accept` attribute constrains — loaded into the editor exactly as a
   * `.md` would, with no error. The input is driven here the same way those
   * routes drive it: a change event carrying a file the dialog would not have
   * offered.
   */
  async function importFile(file: File): Promise<void> {
    const input = await waitFor(() => {
      const element = document.querySelector('input[type="file"]');
      if (!(element instanceof HTMLInputElement)) throw new Error('file input not found');
      return element;
    });
    // `fireEvent.change` rather than `userEvent.upload`: the input is
    // `display: none` (the toolbar button clicks it programmatically), which
    // userEvent's pointer-events checks refuse — and a hidden input is
    // exactly the surface this fix has to hold for.
    Object.defineProperty(input, 'files', { value: [file], configurable: true });
    fireEvent.change(input);
  }

  it('refuses a non-Markdown import instead of loading it as though it were Markdown', async () => {
    server.use(http.get(CONTEXT_PATH, () => HttpResponse.json({ content: 'Stored background', enabled: true })));

    mount();
    await screen.findByTestId('project-context-body');

    await importFile(
      new File(['# My Project\n\nSame content, wrong extension.'], 'not-markdown.txt', { type: 'text/plain' }),
    );

    expect(await screen.findByText('Only Markdown (.md) files can be imported')).toBeInTheDocument();
    // The content must be the STORED one still: a refused import that had
    // already replaced the buffer would be the same data loss with a toast on
    // top.
    await waitFor(() =>
      expect(screen.queryByText(/Same content, wrong extension/)).toBeNull(),
    );
  });

  it('accepts a .md file, and a Markdown file whose MIME type the OS did not name', async () => {
    server.use(http.get(CONTEXT_PATH, () => HttpResponse.json({ content: 'Stored background', enabled: true })));

    mount();
    await screen.findByTestId('project-context-body');

    await importFile(new File(['# Imported by extension'], 'notes.md', { type: '' }));
    await waitFor(() =>
      expect(screen.getByTestId('project-context-char-counter')).toHaveTextContent(
        `${String(MAX_CHARS - '# Imported by extension'.length)} characters left.`,
      ),
    );
    expect(screen.queryByText('Only Markdown (.md) files can be imported')).toBeNull();

    // And the other way round: the right MIME type with a name the OS gave no
    // extension. Refusing this would break a genuine import to fix a fake one.
    await importFile(new File(['# Imported by type'], 'clipboard-paste', { type: 'text/markdown' }));
    await waitFor(() =>
      expect(screen.getByTestId('project-context-char-counter')).toHaveTextContent(
        `${String(MAX_CHARS - '# Imported by type'.length)} characters left.`,
      ),
    );
  });

  it('keeps the saved content when an import is refused before the save refetch resolves', async () => {
    const savedContent = 'Short project overview, well under the limit';
    const initialContext: ProjectContextResponse = {
      id: null, content: '', enabled: true, activation_description: null, updated_at: null,
    };
    const savedContext: ProjectContextResponse = {
      id: '00000007-0000-4000-8001-000000000000', content: savedContent, enabled: true, activation_description: null, updated_at: '2026-10-06T09:00:00Z',
    };
    const bodies: unknown[] = [];
    let getCalls = 0;
    let releaseRefetch: (() => void) | undefined;
    const refetchGate = new Promise<void>((resolve) => { releaseRefetch = resolve; });
    server.use(
      http.get(CONTEXT_PATH, async () => {
        getCalls += 1;
        if (getCalls === 1) return HttpResponse.json(initialContext);
        await refetchGate;
        return HttpResponse.json(savedContext);
      }),
      http.put(CONTEXT_PATH, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json(savedContext);
      }),
    );

    const { container } = mount();
    const user = userEvent.setup();
    installCodeMirrorTestPolyfills();
    try {
      await user.click(await screen.findByTestId('project-context-create-button'));
      const editor = await screen.findByRole('textbox');
      await user.click(editor);
      await user.keyboard(savedContent);
      await waitFor(() => expect(screen.getByTestId('project-context-char-counter'))
        .toHaveTextContent(`${String(MAX_CHARS - savedContent.length)} characters left.`));
      await user.click(screen.getByTestId('project-context-save-button'));

      expect(await screen.findByText('Project Context saved successfully')).toBeInTheDocument();
      await waitFor(() => expect(getCalls).toBe(2));
      expect(bodies).toEqual([{ content: savedContent, enabled: true }]);
      await waitFor(() => expect(screen.getByTestId('project-context-save-button')).toBeDisabled());

      await importFile(new File(['x'.repeat(MAX_CHARS + 1)], 'too-long.md', { type: 'text/markdown' }));
      expect(await screen.findByText('File content exceeds 2500 characters')).toBeInTheDocument();
      expect(container.querySelector('.cm-content')).toHaveTextContent(savedContent);
      expect(screen.getByTestId('project-context-char-counter'))
        .toHaveTextContent(`${String(MAX_CHARS - savedContent.length)} characters left.`);

      // Discard must also use the saved owner response while the GET is held.
      await user.click(editor);
      await user.keyboard(' draft');
      await waitFor(() => expect(screen.getByTestId('project-context-discard-button')).toBeEnabled());
      await user.click(screen.getByTestId('project-context-discard-button'));
      await waitFor(() => expect(container.querySelector('.cm-content')).toHaveTextContent(savedContent));
      expect(container.querySelector('.cm-content')).not.toHaveTextContent(' draft');
    } finally {
      act(() => { releaseRefetch?.(); });
    }
  });

  it('does not let the toggle-triggered background refetch clobber an unsaved edit', async () => {
    let serverContent = '';
    let serverEnabled = false;
    let getCalls = 0;
    server.use(
      http.get(CONTEXT_PATH, () => {
        getCalls += 1;
        return HttpResponse.json({ content: serverContent, enabled: serverEnabled });
      }),
      http.put(CONTEXT_PATH, async ({ request }) => {
        const body = (await request.json()) as { content: string; enabled: boolean };
        // The toggle sends the SAVED content, which is still "" — this
        // handler never receives the typed buffer, matching the real
        // handler's `UpdateProjectContext`.
        serverContent = body.content;
        serverEnabled = body.enabled;
        return HttpResponse.json({ content: body.content, enabled: body.enabled });
      }),
    );

    const { container } = mount();
    const user = userEvent.setup();
    installCodeMirrorTestPolyfills();

    // Nothing saved yet — the empty state, exactly like a fresh scratch
    // project.
    await user.click(await screen.findByTestId('project-context-create-button'));
    await screen.findByTestId('project-context-body');

    // Enable, as `openEditor` does in the E2E journey, to reveal the editor.
    const toggle = await screen.findByRole('switch');
    await user.click(toggle);
    await waitFor(() => expect(toggle).toBeChecked());
    const editor = await waitFor(() => {
      const el = container.querySelector('.cm-content');
      if (!(el instanceof HTMLElement)) throw new Error('CodeMirror content element not found');
      return el;
    });

    const probe = 'Unsaved edit';
    await user.click(editor);
    await user.keyboard(probe);
    // Wait for the PARENT's `content` state, not merely CodeMirror's own
    // document — the char counter renders `MAX_CHARS - content.length`.
    await waitFor(() => expect(screen.getByTestId('project-context-char-counter'))
      .toHaveTextContent(`${String(MAX_CHARS - probe.length)} characters left.`));

    const getsBeforeToggleOff = getCalls;
    await user.click(toggle);
    await waitFor(() => expect(toggle).not.toBeChecked());
    await waitFor(() => expect(screen.getByText(/Project Context is turned off/i)).toBeInTheDocument());

    // The toggle's own PUT-then-invalidate must actually have triggered the
    // background GET this race depends on — not merely asserting an absence.
    await waitFor(() => expect(getCalls).toBeGreaterThan(getsBeforeToggleOff));
    // Give the resolved query time to reach the (guarded) sync effect.
    await new Promise((resolve) => setTimeout(resolve, 150));

    expect(container.querySelector('.cm-content')).toHaveTextContent(probe);
    expect(screen.getByText(/Project Context is turned off/i)).toBeInTheDocument();
  });
});
