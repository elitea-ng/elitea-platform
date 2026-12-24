import type { ReactNode } from 'react';

import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { PipelineDefinitionErrorContext, definitionIssueForNode, type PipelineDefinitionErrorState } from '../lib/flow-editor/definitionErrorContext';
import { getDefinitionTestReason } from '../lib/flow-editor/helpers/pipelineReadiness.helpers';
import { useRegisterFlowNodeSelector } from '../model/flowNodeSelectorStore';
import { PipelineDefinitionAlert } from './PipelineDefinitionAlert';

function Canvas({ select }: { select: (id: string) => void }): ReactNode {
  useRegisterFlowNodeSelector(select);
  return null;
}

function renderAlert(error: PipelineDefinitionErrorState | null, select?: (id: string) => void) {
  return render(
    <PipelineDefinitionErrorContext.Provider value={error}>
      {select ? <Canvas select={select} /> : null}
      <PipelineDefinitionAlert />
    </PipelineDefinitionErrorContext.Provider>,
  );
}

const named: PipelineDefinitionErrorState = { message: 'Node "echo": output "x" is not declared in state.', node: 'echo', reason: 'output "x" is not declared in state' };

describe('PipelineDefinitionAlert', () => {
  it('shows nothing while the definition is valid', () => {
    renderAlert(null);
    expect(screen.queryByTestId('pipeline-definition-error')).not.toBeInTheDocument();
  });

  it('shows the server sentence and a button that selects and centres the named node', async () => {
    const select = vi.fn();
    renderAlert(named, select);
    expect(screen.getByTestId('pipeline-definition-error')).toHaveTextContent(named.message);
    expect(screen.getByText('This pipeline cannot start')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Show node' }));
    expect(select).toHaveBeenCalledWith('echo');
  });

  it('has no button for a refusal that names no node', () => {
    renderAlert({ message: 'State variable "extra": default is not a dict.', node: undefined, reason: undefined }, vi.fn());
    expect(screen.queryByRole('button', { name: 'Show node' })).not.toBeInTheDocument();
  });

  it('has no button when the canvas is not shown', () => {
    renderAlert(named);
    expect(screen.getByTestId('pipeline-definition-error')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Show node' })).not.toBeInTheDocument();
  });
});

describe('definition error on a node and on the Test button', () => {
  it('marks only the named node with the reason', () => {
    expect(definitionIssueForNode(named, 'echo')).toEqual([named.reason]);
    expect(definitionIssueForNode(named, 'other')).toEqual([]);
    expect(definitionIssueForNode(null, 'echo')).toEqual([]);
  });

  it('gives the Test button the same sentence', () => {
    expect(getDefinitionTestReason(named.message)).toBe(`This pipeline cannot start: ${named.message}`);
  });
});
