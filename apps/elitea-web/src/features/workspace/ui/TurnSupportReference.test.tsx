/**
 * The support reference in a desktop turn's error (ADR-0058 E8.13b, issue 2450): the host's `error` event carries
 * the failed call's `support_ref`; the transcript shows it in the shared failure details with Copy. A failure without
 * one shows no reference line, no empty field, and says that none is available.
 */
import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { AgentEvent } from '@/shared/desktop/workspaceIpc';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { replayView } from '../model/turnReducer';
import { TurnTranscript } from './TurnTranscript';

function errorEvent(payload: Extract<AgentEvent, { kind: 'error' }>['payload']): AgentEvent {
  return { turn_id: 't1', seq: 1, kind: 'error', payload };
}

function renderFailure(payload: Extract<AgentEvent, { kind: 'error' }>['payload']): void {
  renderWithTheme(<TurnTranscript view={replayView([errorEvent(payload)])} busy={false} />);
}

describe('a failed desktop turn and its support reference', () => {
  it('shows the reference of a cloud call that failed, with Copy', () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    renderFailure({ code: 'local_work_disabled', message: 'Local work is turned off.', support_ref: 'sr-0123456789abcdef' });

    const details = screen.getByTestId('failure-reference');
    expect(details).toHaveTextContent('Support ref: sr-0123456789abcdef');
    expect(details).toHaveTextContent('Error code: local_work_disabled');
    expect(screen.queryByTestId('failure-reference-no-support-ref')).toBeNull();
    fireEvent.click(screen.getByTestId('failure-reference-copy'));
    expect(writeText).toHaveBeenCalledWith('Error code: local_work_disabled\nSupport ref: sr-0123456789abcdef');
  });

  it("shows the model call's reference on a local turn's failure", () => {
    renderFailure({ code: 'model_gateway.unavailable', message: 'the model gateway is unavailable', execution_id: 'exec-1', support_ref: 'sr-gw-1' });
    expect(screen.getByTestId('failure-reference')).toHaveTextContent('Support ref: sr-gw-1');
  });

  it('shows no reference and no empty field for a failure on this computer alone, and says so', () => {
    renderFailure({ code: 'workspace_busy', message: 'A turn is already running in this workspace.' });

    const details = screen.getByTestId('failure-reference');
    expect(details).not.toHaveTextContent('Support ref');
    expect(details).toHaveTextContent('Error code: workspace_busy');
    expect(screen.getByTestId('failure-reference-no-support-ref')).toHaveTextContent('No support reference is available');
  });

  it("shows a gateway refusal's support reference under its blocked notice, and nothing extra without one", () => {
    renderFailure({ code: 'model_gateway.rate_limited', message: 'the model gateway refused the request', support_ref: 'sr-gw-9' });
    expect(screen.getByTestId('turn-blocked-notices')).toBeInTheDocument();
    expect(screen.getByTestId('failure-reference')).toHaveTextContent('Support ref: sr-gw-9');
  });

  it('adds no details to a blocked notice that came without a support reference', () => {
    renderFailure({ code: 'model_gateway.rate_limited', message: 'the model gateway refused the request' });
    expect(screen.getByTestId('turn-blocked-notices')).toBeInTheDocument();
    expect(screen.queryByTestId('failure-reference')).toBeNull();
  });

  it('drops a reference that is not a plain identifier', () => {
    renderFailure({ code: 'http_502', message: 'the platform answered HTTP 502', support_ref: '<b>call me</b>' });
    expect(screen.getByTestId('failure-reference')).not.toHaveTextContent('call me');
    expect(screen.getByTestId('failure-reference-no-support-ref')).toBeInTheDocument();
  });
});
