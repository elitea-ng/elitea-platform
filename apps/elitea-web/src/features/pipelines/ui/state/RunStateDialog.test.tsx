import { fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { RunStateDialog, type RunStateDialogData } from './RunStateDialog';

function baseData(overrides: Partial<RunStateDialogData> = {}): RunStateDialogData {
  return {
    status: 'Completed',
    label: 'Run #1',
    timeline: [
      { id: 'start', status: 'Completed', created_at: '2024-01-01T00:00:00.000Z', state: { counter: 0 } },
      { id: 'increment', status: 'Completed', created_at: '2024-01-01T00:00:05.000Z', state: { counter: 1 } },
    ],
    ...overrides,
  };
}

describe('RunStateDialog', () => {
  it('renders the run label, status, and each timeline step', () => {
    renderWithTheme(
      <RunStateDialog
        data={baseData()}
        state={{ counter: { type: 'number' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    expect(screen.getByText('Run #1')).toBeInTheDocument();
    expect(screen.getByText('Completed')).toBeInTheDocument();
    expect(screen.getByText('counter')).toBeInTheDocument();
  });

  it('shows a stop button while in progress and calls onStop when clicked', () => {
    const onStop = vi.fn();
    renderWithTheme(
      <RunStateDialog
        data={baseData({ status: 'In progress' })}
        state={{}}
        open
        onClose={vi.fn()}
        onStop={onStop}
        onDelete={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByRole('button', { name: 'Stop run' }));
    expect(onStop).toHaveBeenCalledTimes(1);
  });

  it('shows a delete button once finished and calls onDelete when clicked', () => {
    const onDelete = vi.fn();
    renderWithTheme(
      <RunStateDialog
        data={baseData({ status: 'Completed' })}
        state={{}}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={onDelete}
      />,
    );

    fireEvent.click(screen.getByRole('button', { name: 'Delete run' }));
    expect(onDelete).toHaveBeenCalledTimes(1);
  });

  it('calls onClose from the header close button', () => {
    const onClose = vi.fn();
    renderWithTheme(
      <RunStateDialog
        data={baseData()}
        state={{}}
        open
        onClose={onClose}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    const closeButtons = screen.getAllByRole('button', { name: 'Close' });
    fireEvent.click(closeButtons[0] as HTMLElement);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('selects a different timeline step on click, updating the "Timeline step:" value', () => {
    renderWithTheme(
      <RunStateDialog
        data={baseData()}
        state={{}}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByRole('button', { name: 'start' }));
    expect(screen.getByText('Timeline step:').nextSibling).toHaveTextContent('start');
  });

  it('keys timeline steps by position so a re-executed node (repeated id, e.g. a loop) stays independently selectable', () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});

    renderWithTheme(
      <RunStateDialog
        data={baseData({
          timeline: [
            { id: 'start', status: 'Completed', created_at: '2024-01-01T00:00:00.000Z', state: { counter: 0 } },
            { id: 'loop-node', status: 'Completed', created_at: '2024-01-01T00:00:05.000Z', state: { counter: 1 } },
            { id: 'loop-node', status: 'Completed', created_at: '2024-01-01T00:00:10.000Z', state: { counter: 2 } },
          ],
        })}
        state={{}}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    // React logs a dev warning when sibling elements in a list share a key
    // (`key={step.id}` collides here since both loop entries share the id
    // "loop-node"). No such warning should fire once steps are keyed by
    // their stable position instead.
    const duplicateKeyWarning = consoleError.mock.calls.some(([message]) =>
      typeof message === 'string' && message.includes('same key'),
    );
    expect(duplicateKeyWarning).toBe(false);

    // Both re-executions of the same node render as distinct, independently
    // selectable steps rather than being collapsed into one.
    const loopButtons = screen.getAllByRole('button', { name: 'loop-node' });
    expect(loopButtons).toHaveLength(2);

    fireEvent.click(loopButtons[1] as HTMLElement);
    expect(screen.getByText('Timeline step:').nextSibling).toHaveTextContent('loop-node');

    consoleError.mockRestore();
  });

  it('opens the fullscreen state value modal from a variable accordion', () => {
    renderWithTheme(
      <RunStateDialog
        data={baseData()}
        state={{ counter: { type: 'number' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByText('counter'));
    const fullScreenButtons = screen.getAllByLabelText('Full screen view');
    fireEvent.click(fullScreenButtons[0] as HTMLElement);

    const dialogs = screen.getAllByRole('dialog');
    const valueDialog = dialogs[dialogs.length - 1] as HTMLElement;
    expect(within(valueDialog).getByText('counter')).toBeInTheDocument();
  });

  it('labels the terminal step of a finished run "Final state" and shows the final value (#6883)', () => {
    renderWithTheme(
      <RunStateDialog
        data={baseData({
          timeline: [
            { id: 'start', status: 'Completed', created_at: '2024-01-01T00:00:00.000Z', state: { answer: 'none yet' } },
            { id: 'agent', status: 'Completed', created_at: '2024-01-01T00:00:05.000Z', state: { answer: 'the final answer' } },
            { id: 'agent', status: 'Completed', created_at: '2024-01-01T00:00:06.000Z', state: {} },
          ],
        })}
        state={{ answer: { type: 'str' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    const steps = screen.getAllByRole('button', { name: 'agent' });
    fireEvent.click(steps[1] as HTMLElement);
    expect(screen.getByText('Final state')).toBeInTheDocument();
    expect(screen.queryByText('After')).not.toBeInTheDocument();
    expect(screen.getAllByText('"the final answer"').length).toBeGreaterThan(0);

    // A middle step keeps the plain Before / After pair.
    fireEvent.click(screen.getByRole('button', { name: 'start' }));
    expect(screen.getByText('After')).toBeInTheDocument();
    expect(screen.queryByText('Final state')).not.toBeInTheDocument();
  });

  it('keeps "After" and the step\'s own value on the last step of a paused (Interrupt) run (#6883)', () => {
    // A human-in-the-loop pause resumes later and produces a different state:
    // its last step is not the run's final state.
    renderWithTheme(
      <RunStateDialog
        data={baseData({
          status: 'Interrupt',
          timeline: [
            { id: 'start', status: 'Completed', created_at: '2024-01-01T00:00:00.000Z', state: { answer: 'none yet' } },
            { id: 'agent', status: 'Completed', created_at: '2024-01-01T00:00:05.000Z', state: { answer: 'an interim answer' } },
            { id: 'review', status: 'Interrupt', created_at: '2024-01-01T00:00:06.000Z', state: {} },
          ],
        })}
        state={{ answer: { type: 'str' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByRole('button', { name: 'review' }));
    expect(screen.getByText('After')).toBeInTheDocument();
    expect(screen.queryByText('Final state')).not.toBeInTheDocument();
    // "Before" shows the agent step's value; "After" does not borrow it as a final value.
    expect(screen.getAllByText('"an interim answer"')).toHaveLength(1);
  });

  it('renders grouped timeline steps with Expand all control and surfaces 5b-1 continued node_errors safely', () => {
    renderWithTheme(
      <RunStateDialog
        data={baseData({
          status: 'Completed',
          groupedTimeline: [
            {
              id: 'agent_call',
              status: 'Completed',
              created_at: '2024-01-01T00:00:00.000Z',
              group_id: 'application:call-1',
              scope_id: 'application:call-1',
              group_label: 'Research Agent',
              state: {
                node_errors: [
                  {
                    node: 'agent_call',
                    handled: 'continue',
                    input_step: 1,
                    error: { support_ref: 'ERR-42', message: 'Transient upstream error' },
                  },
                ],
              },
            },
            {
              id: 'nested_llm',
              status: 'Completed',
              created_at: '2024-01-01T00:00:02.000Z',
              group_id: 'application:call-1',
              scope_id: 'application:call-1',
              group_label: 'Research Agent',
              is_nested: true,
              state: { answer: 'nested value' },
            },
          ],
        })}
        state={{ answer: { type: 'str' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    expect(screen.getByTestId('pipeline-run-details-panel')).toBeInTheDocument();
    expect(screen.getByTestId('pipeline-run-details-timeline-expand-all')).toBeInTheDocument();
    expect(screen.getByText(/Failed · continued/)).toBeInTheDocument();
    expect(screen.getByText(/ERR-42/)).toBeInTheDocument();
  });

  it('computes outer-step Before without leaking nested child state and shows Final state on lastOuterIndex (#6883)', () => {
    renderWithTheme(
      <RunStateDialog
        data={baseData({
          status: 'Completed',
          groupedTimeline: [
            {
              id: 'start_outer',
              status: 'Completed',
              created_at: '2024-01-01T00:00:00.000Z',
              state: { answer: 'outer-start' },
            },
            {
              id: 'nested_child',
              status: 'Completed',
              created_at: '2024-01-01T00:00:01.000Z',
              group_id: 'application:call-1',
              scope_id: 'application:call-1',
              group_label: 'Sub Agent',
              is_nested: true,
              state: { answer: 'nested-secret' },
            },
            {
              id: 'final_outer',
              status: 'Completed',
              created_at: '2024-01-01T00:00:02.000Z',
              state: {},
            },
          ],
        })}
        state={{ answer: { type: 'str' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByTestId('pipeline-run-details-timeline-step-2'));
    expect(screen.getByText('Final state')).toBeInTheDocument();
    expect(screen.queryByText('"nested-secret"')).not.toBeInTheDocument();
    expect(screen.getAllByText('"outer-start"').length).toBeGreaterThanOrEqual(2);
  });

  it('resets selectedStep when data.label changes and clamps when steps shrink on a mounted dialog', () => {
    const { rerender } = renderWithTheme(
      <RunStateDialog
        data={baseData({ label: 'Run #1' })}
        state={{ counter: { type: 'number' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByRole('button', { name: 'increment' }));
    expect(screen.getByText('Timeline step:').nextSibling).toHaveTextContent('increment');

    // Shrinking steps clamps selectedStep to the new tail.
    rerender(
      <RunStateDialog
        data={baseData({
          label: 'Run #1',
          timeline: [{ id: 'only_step', status: 'Completed', created_at: '2024-01-01T00:00:00.000Z', state: { counter: 9 } }],
        })}
        state={{ counter: { type: 'number' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );
    expect(screen.getByText('Timeline step:').nextSibling).toHaveTextContent('only_step');

    // Switching to another run resets selectedStep to 0.
    rerender(
      <RunStateDialog
        data={baseData({ label: 'Run #2' })}
        state={{ counter: { type: 'number' } }}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );
    expect(screen.getByText('Timeline step:').nextSibling).toHaveTextContent('start');
  });

  it('surfaces typed failureCode, readable message, and copyable supportRef on errored runs', () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });

    renderWithTheme(
      <RunStateDialog
        data={baseData({
          status: 'Error',
          failureCode: 'AUTHORIZATION_FAILED',
          error: 'Database egress was refused by policy.',
          supportRef: 'exec-support-123',
          timeline: [
            {
              id: 'db_query',
              status: 'Error',
              created_at: '2024-01-01T00:00:00.000Z',
              state: {
                node_errors: [
                  {
                    node: 'db_query',
                    handled: 'continue',
                    code: 'pipeline.db.egress_refused',
                    support_ref: 'node-ref-42',
                    message: 'DB egress refused',
                  },
                ],
              },
            },
          ],
        })}
        state={{}}
        open
        onClose={vi.fn()}
        onStop={vi.fn()}
        onDelete={vi.fn()}
      />,
    );

    const banner = screen.getByTestId('pipeline-run-details-error-banner');
    expect(banner).toHaveTextContent('Authorization refused');
    expect(screen.getByTestId('pipeline-run-details-error-code')).toHaveTextContent('AUTHORIZATION_FAILED');
    expect(banner).toHaveTextContent('Database egress was refused by policy.');
    expect(screen.getByTestId('pipeline-run-details-error-support-ref')).toHaveTextContent('Support ref: exec-support-123');

    fireEvent.click(screen.getByTestId('pipeline-run-details-copy-support-ref'));
    expect(writeText).toHaveBeenCalledWith('exec-support-123');

    expect(screen.getByTestId('pipeline-run-details-continued-failure-code-0')).toHaveTextContent('pipeline.db.egress_refused');
    fireEvent.click(screen.getByTestId('pipeline-run-details-continued-failure-copy-0'));
    expect(writeText).toHaveBeenCalledWith('node-ref-42');
  });
});
