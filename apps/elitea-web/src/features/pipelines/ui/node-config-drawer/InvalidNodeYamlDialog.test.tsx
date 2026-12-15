import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ReactFlowProvider } from '@xyflow/react';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { buildFlowEditorContextValue } from '../../__tests__/testUtils';
import { FlowEditorConstants } from '../../lib/flow-editor/constants';
import { FlowEditorContext } from '../../lib/flow-editor/flowEditorContext';
import type { FlowNode } from '../../lib/flow-editor/reactFlowTypes';
import { usePipelineEditorStore } from '../../model/pipelineEditorStore';
import { FlowNodeConfigDrawer } from './FlowNodeConfigDrawer';

const { PipelineNodeTypes } = FlowEditorConstants;
const node: FlowNode = { id: 'node_1', type: PipelineNodeTypes.LLM, position: { x: 0, y: 0 }, data: { label: 'node_1' }, selected: true };

function Stub(): null {
  return null;
}

function setup(onClose = vi.fn()) {
  const ctx = buildFlowEditorContextValue({
    yamlJsonObject: { entry_point: 'node_1', nodes: [{ id: 'node_1', type: PipelineNodeTypes.LLM }] },
  });
  renderWithTheme(
    <ReactFlowProvider>
      <FlowEditorContext.Provider value={ctx}>
        <FlowNodeConfigDrawer
          flowNodes={[node]}
          nodeTypes={{ [PipelineNodeTypes.LLM]: Stub }}
          selectedNodeId="node_1"
          onClose={onClose}
          onSelectNode={vi.fn()}
        />
      </FlowEditorContext.Provider>
    </ReactFlowProvider>,
  );
  return onClose;
}

async function openInvalidYaml(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.click(screen.getByTestId('pipeline-node-panel-view-toggle').querySelectorAll('button')[1]!);
  const content = document.querySelector('.cm-content');
  if (!(content instanceof HTMLElement)) throw new Error('CodeMirror content element not found');
  await user.click(content);
  await user.keyboard('a: b: c');
  await waitFor(() => expect(usePipelineEditorStore.getState().nodeYamlInvalid).toBe(true));
}

describe('invalid node YAML dialog (#3785)', () => {
  beforeAll(() => {
    // jsdom has no layout: CodeMirror measures text ranges when it scrolls the caret into view.
    const rect = { x: 0, y: 0, width: 0, height: 0, top: 0, left: 0, right: 0, bottom: 0, toJSON: () => ({}) };
    Range.prototype.getClientRects = () => ({ length: 0, item: () => null, [Symbol.iterator]: [][Symbol.iterator] });
    Range.prototype.getBoundingClientRect = () => rect;
  });
  afterEach(() => usePipelineEditorStore.getState().setNodeYamlInvalid(false));

  it('asks before the close button drops invalid YAML; Keep editing stays, Discard closes', async () => {
    const user = userEvent.setup({ delay: null });
    const onClose = setup();
    await openInvalidYaml(user);
    expect(usePipelineEditorStore.getState().nodeYamlInvalid).toBe(true);

    await user.click(screen.getByTestId('pipeline-node-panel-close'));
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByText('Invalid node YAML')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Keep editing' }));
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByTestId('pipeline-node-panel-yaml-error')).toBeInTheDocument();

    await user.click(screen.getByTestId('pipeline-node-panel-close'));
    await user.click(screen.getByRole('button', { name: 'Discard YAML changes' }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('asks before switching to Flow, and Discard restores the stored node and clears the Save hold', async () => {
    const user = userEvent.setup({ delay: null });
    setup();
    await openInvalidYaml(user);

    await user.click(screen.getByTestId('pipeline-node-panel-view-toggle').querySelectorAll('button')[0]!);
    expect(screen.getByText('Invalid node YAML')).toBeInTheDocument();
    expect(screen.getByTestId('pipeline-node-panel-yaml')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Discard YAML changes' }));
    expect(screen.queryByTestId('pipeline-node-panel-yaml')).not.toBeInTheDocument();
    expect(usePipelineEditorStore.getState().nodeYamlInvalid).toBe(false);
  });

  it('closes without a dialog when the YAML is valid', async () => {
    const user = userEvent.setup({ delay: null });
    const onClose = setup();
    await user.click(screen.getByTestId('pipeline-node-panel-close'));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
