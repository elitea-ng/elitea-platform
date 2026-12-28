/**
 * The dismiss control of `ToolModal` is an icon-only `IconButton`.
 *
 * `CloseIcon` renders an `<svg>` with no text, so the button had an empty
 * accessible name. A screen reader announced it as a bare "button". The user
 * could not tell the dismiss control from any other control in the modal.
 *
 * This test names the control by its accessible name. It fails if the
 * `aria-label` goes away again.
 *
 * The rest of the file pins the INPUT | OUTPUT split restored from the
 * baseline (`apps/elitea-ui/src/components/Chat/ToolModal.jsx`): two
 * read-only CodeMirror panes, each with its own language selector and copy
 * button, and the two-part `"<type> - <name>"` title.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { CodeDebugProjectContext } from '@/shared/ui/CodeDebugArtifact';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';

import { extractToolArtifactRefs, isSafeArtifactFilepath } from '../lib/toolArtifactRefs';
import { ToolModal } from './ToolModal';
import { resolveToolModalLanguage } from './ToolModalPane';
import { TraceStepDetailContext } from '../model/traceStepDetail';

installCodeMirrorTestPolyfills();

describe('ToolModal', () => {
  it('names the dismiss control and closes on click', async () => {
    const onClose = vi.fn();
    renderWithTheme(
      <ToolModal
        open
        onClose={onClose}
        toolAction={{ name: 'search_docs' }}
      />,
    );

    expect(screen.getAllByRole('heading', { name: 'search_docs' }).length).toBeGreaterThan(0);

    await userEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('composes the title as "<type> - <name>" when the action carries both', () => {
    renderWithTheme(
      <ToolModal
        open
        onClose={vi.fn()}
        toolAction={{ type: 'toolkit', name: 'Agent Exception Stacktrace' }}
      />,
    );

    expect(
      screen.getAllByRole('heading', { name: 'toolkit - Agent Exception Stacktrace' }).length,
    ).toBeGreaterThan(0);
  });

  it('renders INPUT and OUTPUT as two read-only editors carrying their own text', () => {
    renderWithTheme(
      <ToolModal
        open
        onClose={vi.fn()}
        toolAction={{ name: 'search_docs', toolInputs: { q: 'kittens' }, toolOutputs: 'found 3' }}
      />,
    );

    expect(screen.getByText('INPUT')).toBeInTheDocument();
    expect(screen.getByText('OUTPUT')).toBeInTheDocument();

    const editors = document.body.querySelectorAll('.cm-content');
    expect(editors).toHaveLength(2);
    expect(editors[0]).toHaveTextContent('"q": "kittens"');
    expect(editors[1]).toHaveTextContent('found 3');
    // Read-only: neither pane accepts edits.
    for (const editor of editors) expect(editor).toHaveAttribute('aria-readonly', 'true');
    // A line-number gutter is present in both panes.
    expect(document.body.querySelectorAll('.cm-lineNumbers').length).toBe(2);
  });

  it('falls back to `content` for the OUTPUT pane when there are no toolOutputs', () => {
    renderWithTheme(
      <ToolModal
        open
        onClose={vi.fn()}
        toolAction={{ name: 'search_docs', content: 'plain content' }}
      />,
    );

    const editors = document.body.querySelectorAll('.cm-content');
    expect(editors[1]).toHaveTextContent('plain content');
  });

  it('gives each pane its own language selector defaulting to Auto-detect, plus a copy button', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    // Not `vi.stubGlobal('navigator', {...navigator, ...})` — spreading the
    // real `Navigator` instance drops its prototype (oxlint
    // `no-misused-spread`). Redefining the one property leaves it intact.
    const originalClipboard = Object.getOwnPropertyDescriptor(globalThis.navigator, 'clipboard');
    Object.defineProperty(globalThis.navigator, 'clipboard', { value: { writeText }, configurable: true });

    renderWithTheme(
      <ToolModal
        open
        onClose={vi.fn()}
        toolAction={{ name: 'search_docs', toolInputs: 'in', toolOutputs: 'out' }}
      />,
    );

    const inputSelect = screen.getByLabelText('Content type for INPUT');
    expect(within(inputSelect.parentElement as HTMLElement).getByText('Auto-detect')).toBeInTheDocument();
    expect(screen.getByLabelText('Content type for OUTPUT')).toBeInTheDocument();

    await userEvent.click(screen.getByRole('button', { name: 'Copy OUTPUT' }));
    expect(writeText).toHaveBeenCalledWith('out');

    if (originalClipboard) Object.defineProperty(globalThis.navigator, 'clipboard', originalClipboard);
  });

  it('does not stringify toolInputs or toolOutputs while open={false}, formatting only once opened', () => {
    const inputToJson = vi.fn(() => ({ q: 'lazy' }));
    const outputToJson = vi.fn(() => ({ result: 42 }));
    const toolAction = {
      name: 'lazy_tool',
      toolInputs: { toJSON: inputToJson },
      toolOutputs: { toJSON: outputToJson },
    };

    const { rerender } = renderWithTheme(
      <ToolModal open={false} onClose={vi.fn()} toolAction={toolAction} />,
    );

    expect(inputToJson).not.toHaveBeenCalled();
    expect(outputToJson).not.toHaveBeenCalled();

    rerender(<ToolModal open onClose={vi.fn()} toolAction={toolAction} />);

    expect(inputToJson).toHaveBeenCalledTimes(1);
    expect(outputToJson).toHaveBeenCalledTimes(1);
  });
});

describe('resolveToolModalLanguage', () => {
  it('passes an explicit selection through untouched', () => {
    expect(resolveToolModalLanguage('json', 'not json at all')).toBe('json');
    expect(resolveToolModalLanguage('text', '{"a":1}')).toBe('text');
  });

  it('detects JSON documents under auto', () => {
    expect(resolveToolModalLanguage('auto', '  {"a": 1} ')).toBe('json');
    expect(resolveToolModalLanguage('auto', '[1, 2, 3]')).toBe('json');
  });

  it('falls back to text under auto for anything that is not parseable JSON', () => {
    expect(resolveToolModalLanguage('auto', '{ broken')).toBe('text');
    expect(resolveToolModalLanguage('auto', 'a stack trace')).toBe('text');
    expect(resolveToolModalLanguage('auto', '')).toBe('text');
  });
});

/**
 * #951 — a pin rebuilt from a persisted trace row has no body of its own: the
 * listing that rebuilt it is deliberately light. These pin the ONE request it
 * is allowed to make, and the three cases in which it must make none.
 */
describe('ToolModal on a restored trace pin', () => {
  const restored = { name: 'mock_tool_status', traceStepId: '00000011-0000-4000-8001-000000000000', traceMessageGroupId: '00001121-0000-4000-8001-000000000000' } as const;

  function renderUnderLoader(
    load: (stepId: string, groupId: string) => Promise<{ toolInputs: unknown; output: string }>,
    toolAction: Record<string, unknown> = restored,
  ) {
    return renderWithTheme(
      <TraceStepDetailContext value={load}>
        <ToolModal open onClose={vi.fn()} toolAction={toolAction} />
      </TraceStepDetailContext>,
    );
  }

  it('fetches the step body once and shows it in the OUTPUT pane', async () => {
    const load = vi.fn().mockResolvedValue({ toolInputs: { response_search: 'a' }, output: 'tool.unavailable' });
    renderUnderLoader(load);

    expect(await screen.findByText('tool.unavailable')).toBeInTheDocument();
    expect(load).toHaveBeenCalledExactlyOnceWith('00000011-0000-4000-8001-000000000000', '00001121-0000-4000-8001-000000000000');
    expect(within(screen.getByTestId('tool-modal-pane-input')).getByText(/response_search/)).toBeInTheDocument();
  });

  it('asks for nothing when the action already carries its own body', () => {
    const load = vi.fn();
    renderUnderLoader(load, { ...restored, toolInputs: 'live input', toolOutputs: 'live output' });
    expect(load).not.toHaveBeenCalled();
  });

  it('fetches detail.output for a restored failed step when toolInputs is present but toolOutputs is empty', async () => {
    const load = vi.fn().mockResolvedValue({ toolInputs: { path: 'missing.txt' }, output: 'file_not_found' });
    renderUnderLoader(load, {
      ...restored,
      status: 'error',
      isError: true,
      toolInputs: { path: 'missing.txt' },
      toolOutputs: undefined,
    });

    await vi.waitFor(() => {
      expect(screen.getByTestId('tool-modal-pane-output')).toHaveTextContent('file_not_found');
    });
    expect(load).toHaveBeenCalledExactlyOnceWith('00000011-0000-4000-8001-000000000000', '00001121-0000-4000-8001-000000000000');
  });

  it('asks for nothing for a live pin, which names no trace row', () => {
    const load = vi.fn();
    renderUnderLoader(load, { name: 'mock_tool_status' });
    expect(load).not.toHaveBeenCalled();
  });

  it('leaves the pin as it was when the read fails', async () => {
    const load = vi.fn().mockRejectedValue(new Error('403'));
    renderUnderLoader(load);
    await vi.waitFor(() => { expect(load).toHaveBeenCalled(); });
    expect(screen.getAllByRole('heading', { name: 'mock_tool_status' }).length).toBeGreaterThan(0);
  });

  it('shows parallel - <name> and fan-out metadata/status in INPUT and OUTPUT when a fan-out member failed without trace body', () => {
    const load = vi.fn();
    renderUnderLoader(load, {
      type: 'parallel',
      name: 'send_webhook',
      status: 'error',
      isError: true,
      toolMeta: {
        fanout_status: 'failed',
        fanout_v1: { kind: 'parallel', node: 'publish', member: 'notify', ordinal: 2, total: 2 },
      },
    });
    expect(load).not.toHaveBeenCalled();
    expect(screen.getByRole('heading', { name: 'parallel - send_webhook' })).toBeInTheDocument();
    expect(screen.getByTestId('tool-modal-pane-input').textContent).toContain('"member": "notify"');
    expect(within(screen.getByTestId('tool-modal-pane-output')).getByText(/Status: failed \(parallel branch "notify", 2\/2\)\./)).toBeInTheDocument();
  });

  it('keeps fan-out metadata/status fallback when a restored fan-out trace pin resolves empty, and prefers loaded body when non-empty', async () => {
    const emptyLoad = vi.fn().mockResolvedValue({ toolInputs: undefined, output: '' });
    const fanoutRestored = {
      ...restored,
      type: 'parallel',
      name: 'send_webhook',
      status: 'error',
      isError: true,
      toolMeta: {
        fanout_status: 'failed',
        fanout_v1: { kind: 'parallel', node: 'publish', member: 'notify', ordinal: 2, total: 2 },
      },
    };
    const first = renderUnderLoader(emptyLoad, fanoutRestored);

    await vi.waitFor(() => { expect(emptyLoad).toHaveBeenCalledTimes(1); });
    expect(screen.getByTestId('tool-modal-pane-input').textContent).toContain('"member": "notify"');
    expect(within(screen.getByTestId('tool-modal-pane-output')).getByText(/Status: failed \(parallel branch "notify", 2\/2\)\./)).toBeInTheDocument();
    first.unmount();

    const populatedLoad = vi.fn().mockResolvedValue({ toolInputs: { url: 'https://example.test/hook' }, output: '{"ok":true}' });
    renderUnderLoader(populatedLoad, fanoutRestored);

    await vi.waitFor(() => {
      expect(screen.getByTestId('tool-modal-pane-output').textContent).toContain('{"ok":true}');
    });
    expect(screen.getByTestId('tool-modal-pane-input').textContent).toContain('https://example.test/hook');
    expect(screen.getByTestId('tool-modal-pane-output').textContent).not.toContain('Status: failed');
  });
});

describe('ToolModal clickable artifact chips', () => {
  afterEach(() => {
    delete (globalThis as Record<string, unknown>)['elitea_ui_config'];
    resetConfigForTests();
    resetGeneratedClient();
    vi.restoreAllMocks();
  });

  it('rejects traversal, encoded dot/slash/backslash, and control chars in isSafeArtifactFilepath and extractToolArtifactRefs', () => {
    expect(isSafeArtifactFilepath('/bucket/../secret.html')).toBe(false);
    expect(isSafeArtifactFilepath('/bucket/%2e%2e/secret.html')).toBe(false);
    expect(isSafeArtifactFilepath('/bucket/%2E%2E/secret.html')).toBe(false);
    expect(isSafeArtifactFilepath('/bucket/a%2Fb.html')).toBe(false);
    expect(isSafeArtifactFilepath('/bucket\\secret.html')).toBe(false);
    expect(isSafeArtifactFilepath('/bucket/file\0.html')).toBe(false);
    expect(isSafeArtifactFilepath('/ui-mocks/mockup.html')).toBe(true);

    const refs = extractToolArtifactRefs(
      JSON.stringify({
        attachments: [
          { name: 'evil.html', filepath: '/bucket/../secret.html' },
          { name: 'dot-encoded.html', filepath: '/bucket/%2e%2e/secret.html' },
          { name: 'encoded.html', filepath: '/bucket/a%2Fb.html' },
          { name: 'backslash.html', filepath: '/bucket\\secret.html' },
          { name: 'nul.html', filepath: '/bucket/file\0.html' },
          { name: 'mockup.html', filepath: '/ui-mocks/mockup.html' },
          { name: 'report.csv', filepath: '/exports/report.csv' },
        ],
      }),
    );
    expect(refs.map((r) => r.label)).toEqual(['mockup.html', 'report.csv']);
    expect(refs[0]?.isHtml).toBe(true);
    expect(refs[1]?.isHtml).toBe(false);
  });

  it('renders clickable artifact chips and opens HTML artifacts in the null-origin sandboxed preview', async () => {
    (globalThis as Record<string, unknown>)['elitea_ui_config'] = {
      vite_server_url: '/api/v2',
      vite_base_uri: '/',
      vite_public_project_id: '00000042-0000-4000-8001-000000000000',
    };
    resetConfigForTests();
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(
      http.get('/api/v2/artifacts/objects/00000042-0000-4000-8001-000000000000/ui-mocks/mockup.html', () =>
        new HttpResponse('<!doctype html><html><head></head><body><div>Preview Body</div></body></html>', {
          status: 200,
          headers: { 'Content-Type': 'text/html' },
        }),
      ),
    );

    const user = userEvent.setup();
    renderWithTheme(
      <CodeDebugProjectContext value="00000042-0000-4000-8001-000000000000">
        <ToolModal
          open
          onClose={vi.fn()}
          toolAction={{
            name: 'generate_mockup',
            toolOutputs: JSON.stringify({ attachments: [{ name: 'mockup.html', filepath: '/ui-mocks/mockup.html' }] }),
          }}
        />
      </CodeDebugProjectContext>,
    );

    const chip = screen.getByTestId('tool-modal-artifact-chip');
    expect(chip).toHaveTextContent('mockup.html');
    await user.click(chip);

    const iframe = await screen.findByTestId('html-preview-iframe');
    expect(iframe.getAttribute('sandbox')).toBe('allow-scripts');
    expect(iframe.getAttribute('src')).toBe('/app/preview-sandbox.html');
    const postMessage = vi.fn();
    Object.defineProperty(iframe, 'contentWindow', { configurable: true, value: { postMessage } });
    fireEvent.load(iframe);
    expect(postMessage).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'elitea-html-preview',
        html: expect.stringContaining('Preview Body'),
      }),
      '*',
    );
  });

  it('uses an opaque surface palette background and dark backdrop without MUI overlay bleed-through', () => {
    renderWithTheme(
      <ToolModal
        open
        onClose={vi.fn()}
        toolAction={{ name: 'search_docs', toolInputs: { q: 'kittens' }, toolOutputs: 'found 3' }}
      />,
    );

    const dialog = screen.getByRole('dialog');
    const style = window.getComputedStyle(dialog);
    expect(style.backgroundImage).toBe('none');
    const backdrop = document.querySelector('.MuiBackdrop-root');
    expect(backdrop).not.toBeNull();
    expect(window.getComputedStyle(backdrop as Element).backgroundColor).toBe('rgba(6, 9, 18, 0.78)');
  });
});
