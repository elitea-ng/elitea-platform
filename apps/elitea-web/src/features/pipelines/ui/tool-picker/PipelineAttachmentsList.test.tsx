import { act, renderHook } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithRouterAndProject } from '../../__tests__/testUtils';
import type { FlowNode } from '../../lib/flow-editor/reactFlowTypes';
import type { PickerToolEntry } from '../../lib/tool-picker/toolPicker.types';
import { useFlowNodeSelector, useRegisterFlowNodeSelector, type FlowNodeSelector } from '../../model/flowNodeSelectorStore';
import { usePipelineAttachmentsStore } from '../../model/pipelineAttachmentsStore';
import { usePipelineYamlStore } from '../../model/pipelineYamlStore';
import { useFlowEditorNodeSelection } from '../useFlowEditorLifecycle';
import { PipelineAttachmentsList } from './PipelineAttachmentsList';

/*
 * The #3783 follow-up: a "Used by" chip on a pipeline Tools entry selects its
 * node on the canvas. `PipelineAttachmentsList` used to pass no
 * `onSelectNode`, so the chip was a plain label and a click did nothing.
 */

const BASE = '/api/v2';
const PROJECT_ID = 'proj-1';
const TOOL: PickerToolEntry = { id: '00000001-0000-4000-8001-000000000000', type: 'github', name: 'GitHub', toolkit_name: 'gh' };
const YAML = { nodes: [{ id: 'n1', type: 'toolkit', toolkit_name: 'gh' }] };

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/toolkits/prompt_lib/${PROJECT_ID}`, () => HttpResponse.json({})),
    http.get(`${BASE}/elitea_core/platform_settings/prompt_lib`, () =>
      HttpResponse.json({ mcp_enabled: true, mcp_in_menu_enabled: true }),
    ),
  );
  usePipelineAttachmentsStore.getState().seed('v1', [TOOL]);
  usePipelineYamlStore.setState({ yamlJsonObject: YAML, initYamlJsonObject: YAML });
});

afterEach(() => {
  usePipelineAttachmentsStore.getState().deactivate();
  resetGeneratedClient();
  vi.restoreAllMocks();
});

function SelectorHost({ selector, children }: { readonly selector: FlowNodeSelector | null; readonly children: ReactNode }): ReactNode {
  useRegisterFlowNodeSelector(selector);
  return children;
}

function renderList(selector: FlowNodeSelector | null) {
  return renderWithRouterAndProject(
    <SelectorHost selector={selector}>
      <PipelineAttachmentsList projectId={PROJECT_ID} versionStatus="draft" attachmentToolkitId={undefined} disabled={false} />
    </SelectorHost>,
    PROJECT_ID,
  );
}

describe('PipelineAttachmentsList "Used by" chips', () => {
  it('selects the node on the canvas when a chip is clicked', async () => {
    const user = userEvent.setup();
    const selectNode = vi.fn<FlowNodeSelector>();
    const { findByTestId } = renderList(selectNode);

    const chip = await findByTestId('pipeline-tool-card-used-by');
    expect(chip).toHaveTextContent('n1');
    await user.click(chip);
    expect(selectNode).toHaveBeenCalledWith('n1');
  });

  it('leaves the chip a plain label when no canvas is shown', async () => {
    const { findByTestId } = renderList(null);

    const chip = await findByTestId('pipeline-tool-card-used-by');
    expect(chip).not.toHaveClass('MuiChip-clickable');
  });
});

describe('useFlowEditorNodeSelection publishes its select callback', () => {
  const nodes: readonly FlowNode[] = [
    { id: 'n1', type: 'toolkit', position: { x: 0, y: 0 }, data: {} },
    { id: 'n2', type: 'toolkit', position: { x: 0, y: 0 }, data: {} },
  ];

  it('while the canvas is shown; selects and reveals only a node on the canvas', () => {
    const setFlowNodes = vi.fn();
    const revealNode = vi.fn();
    const { result, rerender, unmount } = renderHook(
      ({ shown }: { shown: boolean }) => ({
        selection: useFlowEditorNodeSelection(nodes, setFlowNodes, undefined, shown, revealNode),
        selector: useFlowNodeSelector(),
      }),
      { initialProps: { shown: true } },
    );

    expect(result.current.selector).not.toBeNull();
    act(() => result.current.selector?.('n2'));
    const updater = setFlowNodes.mock.calls[0]?.[0] as (prev: readonly FlowNode[]) => readonly FlowNode[];
    expect(updater(nodes).map((node) => [node.id, node.selected])).toEqual([
      ['n1', false],
      ['n2', true],
    ]);
    expect(revealNode).toHaveBeenCalledWith('n2');

    // An id the canvas does not hold leaves the selection (and the open drawer) alone.
    act(() => result.current.selector?.('gone'));
    expect(setFlowNodes).toHaveBeenCalledTimes(1);
    expect(revealNode).toHaveBeenCalledTimes(1);

    rerender({ shown: false });
    expect(result.current.selector).toBeNull();

    rerender({ shown: true });
    expect(result.current.selector).not.toBeNull();
    unmount();
    const after = renderHook(() => useFlowNodeSelector());
    expect(after.result.current).toBeNull();
  });
});
