import type { ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import type { TestToolkitToolOutcome } from '../../api/toolkitTestRun';

import { TestToolResultPanel } from './TestToolResultPanel';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function renderPanel(ui: ReactElement) {
  return render(
    <ThemeProvider
      theme={theme}
      defaultMode={DEFAULT_COLOR_SCHEME}
    >
      {ui}
    </ThemeProvider>,
  );
}

function renderOutcome(outcome: TestToolkitToolOutcome | undefined, isRunning = false) {
  return renderPanel(
    <TestToolResultPanel
      outcome={outcome}
      isRunning={isRunning}
    />,
  );
}

describe('TestToolResultPanel', () => {
  it('renders nothing before the first run', () => {
    renderOutcome(undefined);
    expect(screen.queryByTestId('test-tool-result')).not.toBeInTheDocument();
  });

  it('shows a running state while the request is in flight', () => {
    renderOutcome(undefined, true);
    expect(screen.getByTestId('test-tool-result')).toHaveAttribute('data-status', 'running');
  });

  it('shows the tool’s own result payload, pretty-printed', () => {
    renderOutcome({ kind: 'ok', result: { branches: ['main', 'dev'] }, truncated: false });

    expect(screen.getByTestId('test-tool-result')).toHaveAttribute('data-status', 'ok');
    // The RAW result is what the legacy panel showed and what a person testing
    // a credential reads: the branch names have to be on screen.
    expect(screen.getByTestId('test-tool-result-payload').textContent).toContain('main');
    expect(screen.getByTestId('test-tool-result-payload').textContent).toContain('dev');
    expect(screen.queryByTestId('test-tool-result-truncated')).not.toBeInTheDocument();
  });

  it('shows a string result as it came, without JSON quoting', () => {
    renderOutcome({ kind: 'ok', result: 'plain text answer', truncated: true });

    expect(screen.getByTestId('test-tool-result-payload')).toHaveTextContent('plain text answer');
    expect(screen.getByTestId('test-tool-result-payload').textContent).not.toContain('"plain');
    expect(screen.getByTestId('test-tool-result-truncated')).toBeInTheDocument();
  });

  // Issue 3680: the result had no copy action.
  it('copies the shown result with one click and says so', async () => {
    const user = userEvent.setup();
    renderOutcome({ kind: 'ok', result: { branches: ['main', 'dev'] }, truncated: false });

    await user.click(screen.getByRole('button', { name: 'Copy result' }));

    expect(await screen.findByTestId('test-tool-result-copy-status')).toHaveTextContent('Text copied to clipboard.');
    await expect(navigator.clipboard.readText()).resolves.toBe(JSON.stringify({ branches: ['main', 'dev'] }, null, 2));
  });

  it('drops the copy confirmation when a new result replaces the copied one', async () => {
    const user = userEvent.setup();
    const view = renderOutcome({ kind: 'ok', result: 'first', truncated: false });
    await user.click(screen.getByRole('button', { name: 'Copy result' }));
    expect(await screen.findByTestId('test-tool-result-copy-status')).toBeInTheDocument();
    view.rerender(
      <ThemeProvider
        theme={theme}
        defaultMode={DEFAULT_COLOR_SCHEME}
      >
        <TestToolResultPanel
          outcome={{ kind: 'ok', result: 'second', truncated: false }}
          isRunning={false}
        />
      </ThemeProvider>,
    );
    expect(screen.queryByTestId('test-tool-result-copy-status')).not.toBeInTheDocument();
  });

  it('offers no copy action on a refusal, which has no result to copy', () => {
    renderOutcome({ kind: 'failure', message: 'The run failed.' });
    expect(screen.queryByRole('button', { name: 'Copy result' })).not.toBeInTheDocument();
  });

  it('keeps the four refusals apart, each with the server’s own sentence', () => {
    const cases = [
      { outcome: { kind: 'toolError', message: 'the tool said no' }, status: 'toolError' },
      { outcome: { kind: 'unsupportedToolkit', message: 'this deployment cannot build it' }, status: 'unsupportedToolkit' },
      { outcome: { kind: 'unknownTool', message: 'no tool by that name' }, status: 'unknownTool' },
      { outcome: { kind: 'failure', message: 'indexer service not available' }, status: 'failure' },
    ] as const satisfies readonly { outcome: TestToolkitToolOutcome & { message: string }; status: string }[];

    for (const testCase of cases) {
      const { unmount } = renderOutcome(testCase.outcome);
      const panel = screen.getByTestId('test-tool-result');
      expect(panel).toHaveAttribute('data-status', testCase.status);
      expect(panel).toHaveTextContent(testCase.outcome.message);
      unmount();
    }
  });

  it('keeps the job id of a run that outlived the bounded wait', () => {
    renderOutcome({ kind: 'timeout', taskId: 'job-42', message: 'still running' });

    expect(screen.getByTestId('test-tool-result')).toHaveAttribute('data-status', 'timeout');
    // The run has NOT failed — it is still going server-side, and this id is
    // the only handle anyone has on it afterwards.
    expect(screen.getByTestId('test-tool-result-task-id')).toHaveTextContent('job-42');
  });

  it('omits the job-id line for a timeout the server named no task for', () => {
    renderOutcome({ kind: 'timeout', taskId: undefined, message: 'still running' });

    expect(screen.getByTestId('test-tool-result')).toHaveAttribute('data-status', 'timeout');
    expect(screen.queryByTestId('test-tool-result-task-id')).not.toBeInTheDocument();
  });

  // Issue 3955: an MCP tool answers `{"output": "…"}`; the page showed that
  // JSON with literal `\n` escapes instead of the text.
  it('shows a result that wraps one string as that string, line breaks and all', () => {
    renderOutcome({ kind: 'ok', result: { output: 'Available Libraries:\n- Title: React' }, truncated: false });

    const payload = screen.getByTestId('test-tool-result-payload');
    expect(payload.textContent).toBe('Available Libraries:\n- Title: React');
    expect(payload.textContent).not.toContain('\\n');
    expect(payload.textContent).not.toContain('"output"');
  });

  it('keeps an object with more than one field as JSON', () => {
    renderOutcome({ kind: 'ok', result: { output: 'text', status: 'ok' }, truncated: false });
    expect(screen.getByTestId('test-tool-result-payload').textContent).toContain('"status": "ok"');
  });

  // Only a text wrapper is unwrapped: any other single string field is data.
  it('keeps a single field that is not a text wrapper as JSON', () => {
    renderOutcome({ kind: 'ok', result: { error: 'forbidden' }, truncated: false });
    expect(screen.getByTestId('test-tool-result-payload').textContent).toContain('"error": "forbidden"');
  });

  it('names the tool alone for a result read by polling, which this page did not time', () => {
    renderPanel(<TestToolResultPanel outcome={{ kind: 'ok', result: 'done', truncated: false }} isRunning={false} run={{ toolName: 'resolve-library-id' }} />);
    expect(screen.getByTestId('test-tool-result-summary')).toHaveTextContent(/^resolve-library-id$/);
  });

  // Issue 3955: the result names the tool and how long it took, as v1 did.
  it('heads a settled run with the tool name and its duration', () => {
    renderPanel(
      <TestToolResultPanel
        outcome={{ kind: 'ok', result: 'done', truncated: false }}
        isRunning={false}
        run={{ toolName: 'resolve-library-id', durationMs: 3859 }}
      />,
    );
    expect(screen.getByTestId('test-tool-result-summary')).toHaveTextContent('resolve-library-id (3.86 s round trip)');
  });

  it('shows no summary for a result it has no run for', () => {
    renderOutcome({ kind: 'ok', result: 'done', truncated: false });
    expect(screen.queryByTestId('test-tool-result-summary')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Clear the result' })).not.toBeInTheDocument();
  });

  // Issue 3955: one click empties the result.
  it('clears the result with one click', async () => {
    const user = userEvent.setup();
    const onClear = vi.fn();
    renderPanel(
      <TestToolResultPanel
        outcome={{ kind: 'toolError', message: 'the tool said no' }}
        isRunning={false}
        onClear={onClear}
      />,
    );
    await user.click(screen.getByRole('button', { name: 'Clear the result' }));
    expect(onClear).toHaveBeenCalledTimes(1);
  });
});
