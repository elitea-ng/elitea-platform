/**
 * The tool pin's PARTIAL OUTPUT state (#956).
 *
 * A tool result larger than one output frame arrives as chunks. When one of
 * them is lost — or the assembly does not match the digest its producer
 * stamped — the pin holds a PREFIX, and a prefix of a document reads exactly
 * like a complete short one. The row has to say which it is; that is the whole
 * reason the reducer carries the flag this file renders.
 */
import { describe, expect, it, vi } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { parseBlockedNotice } from '@elitea/client-core/stream';

import { blockedNoticeExampleValues } from '@/test/blockedNoticeExamples';

import { ActionView, ToolModalErrorBoundary } from './ActionView';
import { TraceStepDetailContext } from '../model/traceStepDetail';

installCodeMirrorTestPolyfills();

describe('ActionView', () => {
  it('shows the blocked notice of a refused call (ADR-0058 E6.3)', () => {
    const notice = parseBlockedNotice(blockedNoticeExampleValues().BlockedNoticeEgressRefused);
    renderWithTheme(<ActionView action={{ name: 'fetch', status: 'error', isError: true, content: 'refused', blockedNotice: notice }} />);
    const card = screen.getByTestId('blocked-notice');
    expect(card).toHaveAttribute('data-kind', 'egress_refused');
    expect(card).toHaveTextContent('A connection to an outside address was refused.');
    expect(screen.getByTestId('blocked-notice-copy')).toBeEnabled();
  });

  it('says so when a chunked tool output did not arrive whole', () => {
    renderWithTheme(
      <ActionView
        action={{ name: 'read_file', toolOutputs: 'the first 30k of it…', toolOutputPartial: true }}
      />,
    );

    expect(screen.getByTestId('chat-tool-action-partial-output')).toHaveTextContent(/partial output/i);
  });

  it('collapses settled output by default, expands inline metadata + View details on click, and opens ToolModal from View details', async () => {
    const user = userEvent.setup();
    renderWithTheme(
      <ActionView
        action={{
          name: 'read_file',
          status: 'complete',
          created_at: '2026-12-04T10:00:00.000Z',
          ended_at: '2026-12-04T10:00:00.290Z',
          timestamp: '2026-12-04T10:00:00.290Z',
          toolOutputs: 'a short result',
        }}
      />,
    );

    expect(screen.queryByTestId('chat-tool-action-partial-output')).toBeNull();
    expect(screen.getByTestId('chat-tool-action')).not.toHaveTextContent('a short result');
    await user.click(screen.getByTestId('chat-tool-action'));
    expect(screen.getByTestId('chat-tool-action-meta')).toHaveTextContent('290ms · Complete');
    expect(screen.getByTestId('chat-tool-action-preview')).toHaveTextContent('a short result');
    expect(screen.queryByRole('dialog')).toBeNull();
    await user.click(screen.getByTestId('chat-tool-action-view-details'));
    expect(await screen.findByRole('dialog')).toHaveTextContent('a short result');
  });

  it('says nothing of the kind for a chunked output that DID arrive whole', () => {
    renderWithTheme(
      <ActionView action={{ name: 'read_file', toolOutputs: 'all of it', toolOutputPartial: false }} />,
    );

    expect(screen.queryByTestId('chat-tool-action-partial-output')).toBeNull();
  });

  it('shows a readable fallback status for a fan-out member without text delta and keeps streamed progress', () => {
    const { rerender } = renderWithTheme(
      <ActionView
        action={{
          type: 'parallel',
          name: 'send_webhook',
          status: 'error',
          isError: true,
          toolMeta: {
            fanout_status: 'failed',
            fanout_v1: { kind: 'parallel', node: 'publish', member: 'notify', ordinal: 2, total: 2 },
          },
        }}
      />,
    );

    expect(screen.getByTestId('chat-tool-action')).toHaveTextContent('Parallel branch "notify" (2/2) — failed');

    rerender(
      <ActionView
        action={{
          type: 'parallel',
          name: 'write_report',
          status: 'complete',
          content: 'wrote report.json',
          toolMeta: {
            fanout_status: 'end',
            fanout_v1: { kind: 'parallel', node: 'publish', member: 'report', ordinal: 1, total: 2 },
          },
        }}
      />,
    );
    expect(screen.getByTestId('chat-tool-action')).toHaveTextContent('write_report');
    expect(screen.getByTestId('chat-tool-action')).not.toHaveTextContent('wrote report.json');
  });

  it('does not mount ToolModal or stringify complex inputs while closed across many rows, and lazy-mounts on click', async () => {
    const serializeSpy = vi.fn(() => ({ nested: 'value' }));
    const actions = Array.from({ length: 50 }, (_, index) => ({
      name: `tool_${index}`,
      toolInputs: { toJSON: serializeSpy },
      toolOutputs: 'ok',
    }));

    renderWithTheme(
      <div>
        {actions.map(action => (
          <ActionView key={action.name} action={action} />
        ))}
      </div>,
    );

    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.body.querySelectorAll('.cm-content')).toHaveLength(0);
    expect(serializeSpy).not.toHaveBeenCalled();

    const rows = screen.getAllByTestId('chat-tool-action');
    await userEvent.click(rows[0]!);
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(serializeSpy).not.toHaveBeenCalled();

    await userEvent.click(within(rows[0]!).getByTestId('chat-tool-action-view-details'));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    expect(serializeSpy).toHaveBeenCalledTimes(1);
  });

  it('catches a modal render/chunk failure in ToolModalErrorBoundary and lets the user close it cleanly', async () => {
    const consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const onClose = vi.fn();
    function Bomb(): never {
      throw new Error('chunk fetch failed');
    }
    try {
      renderWithTheme(
        <ToolModalErrorBoundary onClose={onClose}>
          <Bomb />
        </ToolModalErrorBoundary>,
      );

      expect(screen.getByText('Failed to load tool details')).toBeInTheDocument();
      await userEvent.click(screen.getByRole('button', { name: 'Close' }));
      expect(onClose).toHaveBeenCalledTimes(1);
    } finally {
      consoleErrorSpy.mockRestore();
    }
  });

  it('restores failed tool error text into collapsed, expanded, and ToolModal OUTPUT when toolInputs is present but toolOutputs is empty', async () => {
    const load = vi.fn().mockResolvedValue({ toolInputs: { path: 'missing.txt' }, output: 'file_not_found' });
    renderWithTheme(
      <TraceStepDetailContext value={load}>
        <ActionView
          action={{
            name: 'read_file',
            type: 'tool',
            status: 'error',
            isError: true,
            toolInputs: { path: 'missing.txt' },
            traceStepId: '00000007-0000-4000-8001-000000000000',
            traceMessageGroupId: '00000077-0000-4000-8001-000000000000',
          }}
        />
      </TraceStepDetailContext>,
    );

    await vi.waitFor(() => {
      expect(screen.getByTestId('chat-tool-action')).toHaveTextContent('file_not_found');
    });
    expect(load).toHaveBeenCalledWith('00000007-0000-4000-8001-000000000000', '00000077-0000-4000-8001-000000000000');

    await userEvent.click(screen.getByTestId('chat-tool-action'));
    expect(screen.getByTestId('chat-tool-action-panel')).toHaveTextContent('file_not_found');
    expect(screen.getByTestId('chat-tool-action-preview')).toHaveTextContent('file_not_found');

    await userEvent.click(screen.getByTestId('chat-tool-action-view-details'));
    const outputPane = await screen.findByTestId('tool-modal-pane-output');
    expect(outputPane).toHaveTextContent('file_not_found');
  });
});
