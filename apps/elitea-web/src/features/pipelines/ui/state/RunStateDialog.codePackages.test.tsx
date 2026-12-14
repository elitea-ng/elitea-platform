import { act, renderHook, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { useRunEvent } from '../../lib/flow-editor/hooks/useRunEvent';
import type { FlowNode, SetFlowNodes } from '../../lib/flow-editor/reactFlowTypes';
import { RunStateDialog, type RunStateDialogData } from './RunStateDialog';

// #3667: a preparer-side refusal reaches the editor as its own registered
// sentence under PIPELINE_CODE_FAILED, not the generic preparation error.
const LOCK_MISMATCH = 'The Code node did not run because a package it resolves differs from the integrity its package lock pins.';
const NOT_ALLOWED = "The Code node did not run because it declares a package that the platform's Code package allowlist does not name.";

function settleCodeRun(message: string): RunStateDialogData {
  const response = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee';
  let nodes: readonly FlowNode[] = [{ id: 'count', type: 'code', position: { x: 0, y: 0 }, data: {} }];
  const setFlowNodes = vi.fn<SetFlowNodes>(updater => {
    nodes = typeof updater === 'function' ? updater(nodes as FlowNode[]) : updater;
  });
  const { result } = renderHook(() => useRunEvent(setFlowNodes, { nodes: [{ id: 'count' }] }));
  act(() => result.current.onRcvAgentEvent({ type: 'agent_start', message_id: response, execution_generation: '1', response_metadata: {} }));
  act(() => result.current.onRcvAgentEvent({ type: 'agent_llm_start', response_metadata: { metadata: { langgraph_node: 'count' } } }));
  act(() =>
    result.current.onRcvAgentEvent({
      type: 'execution.failed',
      message_id: response,
      execution_generation: '1',
      code: 'PIPELINE_CODE_FAILED',
      content: message,
      response_metadata: {},
    }),
  );
  const data = result.current.pipelineRunNodes[0]?.data;
  if (!data) throw new Error('The run did not settle');
  return { ...data, label: 'Run #1' } as RunStateDialogData;
}

describe('Code package refusals in the run details', () => {
  it.each([
    ['the lock mismatch', LOCK_MISMATCH],
    ['the allowlist refusal', NOT_ALLOWED],
  ])('shows %s message on the Code node run error', (_name, message) => {
    const data = settleCodeRun(message);
    expect(data).toMatchObject({ status: 'Error', error: message, failureCode: 'PIPELINE_CODE_FAILED' });

    renderWithTheme(
      <RunStateDialog data={data} state={{}} open onClose={vi.fn()} onStop={vi.fn()} onDelete={vi.fn()} />,
    );

    const banner = screen.getByTestId('pipeline-run-details-error-banner');
    expect(banner).toHaveTextContent(message);
    expect(banner).not.toHaveTextContent('Code dependency preparation failed');
    expect(screen.getByTestId('pipeline-run-details-error-code')).toHaveTextContent('PIPELINE_CODE_FAILED');
  });
});
