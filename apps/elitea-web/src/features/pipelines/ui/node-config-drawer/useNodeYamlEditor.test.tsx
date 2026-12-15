import type { ReactNode } from 'react';
import { act, renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { usePipelineEditorStore } from '../../model/pipelineEditorStore';
import { buildFlowEditorContextValue } from '../../__tests__/testUtils';
import { FlowEditorContext, type FlowEditorContextValue } from '../../lib/flow-editor/flowEditorContext';
import { MAX_NODE_YAML_BYTES, useNodeYamlEditor } from './useNodeYamlEditor';

function makeWrapper(overrides: Partial<FlowEditorContextValue> = {}) {
  const ctx = buildFlowEditorContextValue({
    yamlJsonObject: {
      entry_point: 'node_1',
      nodes: [
        { id: 'node_1', type: 'printer', final_message: 'hello', transition: 'END' },
        { id: 'other_node', type: 'llm' },
      ],
    },
    ...overrides,
  });

  function Wrapper({ children }: { readonly children: ReactNode }): ReactNode {
    return <FlowEditorContext.Provider value={ctx}>{children}</FlowEditorContext.Provider>;
  }

  return { ctx, Wrapper };
}

describe('useNodeYamlEditor invalid state (#3785)', () => {
  it('reports a one-line parser reason, holds Save while invalid, and discardDraft restores the stored node', () => {
    const { Wrapper } = makeWrapper();
    const { result, unmount } = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1' }), { wrapper: Wrapper });
    act(() => {
      result.current.onChangeCode('type: llm: : [');
    });
    expect(result.current.error).toMatch(/^Invalid YAML: [^\n]+$/);
    expect(result.current.error).not.toMatch(/\(\d+:\d+\)/);
    expect(usePipelineEditorStore.getState().nodeYamlInvalid).toBe(true);

    act(() => {
      result.current.discardDraft();
    });
    expect(result.current.error).toBeNull();
    expect(result.current.code).toContain('id: node_1');
    expect(usePipelineEditorStore.getState().nodeYamlInvalid).toBe(false);

    act(() => {
      result.current.onChangeCode('type: llm: : [');
    });
    unmount();
    expect(usePipelineEditorStore.getState().nodeYamlInvalid).toBe(false);
  });
});

describe('useNodeYamlEditor', () => {
  it('serializes the selected node and applies valid edits', () => {
    const setYamlJsonObject = vi.fn();
    const { Wrapper } = makeWrapper({ setYamlJsonObject });
    const { result } = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1' }), { wrapper: Wrapper });

    expect(result.current.code).toContain('id: node_1');
    expect(result.current.error).toBeNull();

    act(() => {
      result.current.onChangeCode('id: node_1\ntype: printer\nfinal_message: updated\ntransition: END\n');
    });

    expect(result.current.error).toBeNull();
    expect(setYamlJsonObject).toHaveBeenCalledTimes(1);
    const written = setYamlJsonObject.mock.calls[0]?.[0] as { readonly nodes?: readonly { readonly id: string; readonly final_message?: string }[] };
    expect(written.nodes?.find((node) => node.id === 'node_1')?.final_message).toBe('updated');
  });

  it('accepts YAML at exactly MAX_NODE_YAML_BYTES and rejects MAX_NODE_YAML_BYTES + 1', () => {
    const setYamlJsonObject = vi.fn();
    const { Wrapper } = makeWrapper({ setYamlJsonObject });
    const { result } = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1' }), { wrapper: Wrapper });

    const prefix = 'id: node_1\ntype: printer\ntransition: END\nfinal_message: ';
    const exactPayload = `${prefix}${'a'.repeat(MAX_NODE_YAML_BYTES - prefix.length)}`;
    expect(new TextEncoder().encode(exactPayload).length).toBe(MAX_NODE_YAML_BYTES);

    act(() => {
      result.current.onChangeCode(exactPayload);
    });
    expect(result.current.error).toBeNull();
    expect(setYamlJsonObject).toHaveBeenCalledTimes(1);

    const overLimitPayload = `${exactPayload}b`;
    expect(new TextEncoder().encode(overLimitPayload).length).toBe(MAX_NODE_YAML_BYTES + 1);

    act(() => {
      result.current.onChangeCode(overLimitPayload);
    });
    expect(result.current.error).toBe('The node YAML exceeds the maximum allowed size.');
    expect(setYamlJsonObject).toHaveBeenCalledTimes(1);
  });

  it('rejects YAML anchors and aliases (including YAML 1.2 punctuation anchors) before load', () => {
    const setYamlJsonObject = vi.fn();
    const { Wrapper } = makeWrapper({ setYamlJsonObject });
    const { result } = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1' }), { wrapper: Wrapper });

    act(() => {
      result.current.onChangeCode('id: node_1\ntype: printer\na: &bomb [1, 2]\nb: *bomb\n');
    });
    expect(result.current.error).toBe('YAML anchors and aliases are not supported in node YAML.');

    act(() => {
      result.current.onChangeCode('id: node_1\ntype: printer\na: &.1 [1, 2]\nb: *.1\n');
    });
    expect(result.current.error).toBe('YAML anchors and aliases are not supported in node YAML.');

    act(() => {
      result.current.onChangeCode('id: node_1\ntype: printer\na: &!a foo\nb: *!a\n');
    });
    expect(result.current.error).toBe('YAML anchors and aliases are not supported in node YAML.');
    expect(setYamlJsonObject).not.toHaveBeenCalled();
  });

  it('accepts Python *args in code nodes and Markdown *emphasis* in prompt/message scalars', () => {
    const setYamlJsonObject = vi.fn();
    const { Wrapper } = makeWrapper({
      setYamlJsonObject,
      yamlJsonObject: {
        entry_point: 'code_1',
        nodes: [
          { id: 'code_1', type: 'code', code: { type: 'fixed', value: 'pass' } },
          { id: 'node_1', type: 'printer', final_message: 'hello', transition: 'END' },
        ],
      },
    });

    const codeHook = renderHook(() => useNodeYamlEditor({ nodeId: 'code_1' }), { wrapper: Wrapper });
    act(() => {
      codeHook.result.current.onChangeCode(
        'id: code_1\ntype: code\ncode:\n  type: fixed\n  value: |\n    def fn(a, *args, **kwargs):\n      return args\n',
      );
    });
    expect(codeHook.result.current.error).toBeNull();
    expect(setYamlJsonObject).toHaveBeenCalledTimes(1);

    const printerHook = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1' }), { wrapper: Wrapper });
    act(() => {
      printerHook.result.current.onChangeCode(
        'id: node_1\ntype: printer\nfinal_message: "Use *emphasis* and & symbols freely"\ntransition: END\n',
      );
    });
    expect(printerHook.result.current.error).toBeNull();
    expect(setYamlJsonObject).toHaveBeenCalledTimes(2);
  });

  it('rejects non-single-node YAML, missing id, type changes, and duplicate ids', () => {
    const setYamlJsonObject = vi.fn();
    const { Wrapper } = makeWrapper({ setYamlJsonObject });
    const { result } = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1' }), { wrapper: Wrapper });

    act(() => {
      result.current.onChangeCode('- id: node_1\n- id: node_2\n');
    });
    expect(result.current.error).toBe('The node YAML must describe exactly one node.');

    act(() => {
      result.current.onChangeCode('type: printer\n');
    });
    expect(result.current.error).toBe('Name is required');

    act(() => {
      result.current.onChangeCode('id: node_1\ntype: llm\n');
    });
    expect(result.current.error).toBe("Node type can't be changed in the node YAML.");

    act(() => {
      result.current.onChangeCode('id: other_node\ntype: printer\n');
    });
    expect(result.current.error).toContain('used by other nodes');
    expect(setYamlJsonObject).not.toHaveBeenCalled();
  });

  it('checks setYamlJsonObject === false on rename before mutating flow nodes/edges', () => {
    const setYamlJsonObject = vi.fn(() => false);
    const setFlowNodes = vi.fn();
    const setFlowEdges = vi.fn();
    const onRenamed = vi.fn();
    const { Wrapper } = makeWrapper({ setYamlJsonObject, setFlowNodes, setFlowEdges });
    const { result } = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1', onRenamed }), { wrapper: Wrapper });

    act(() => {
      result.current.onChangeCode('id: renamed_node\ntype: printer\ntransition: END\n');
    });

    expect(setYamlJsonObject).toHaveBeenCalledTimes(1);
    expect(setFlowNodes).not.toHaveBeenCalled();
    expect(setFlowEdges).not.toHaveBeenCalled();
    expect(onRenamed).not.toHaveBeenCalled();
  });

  it('ignores writes when disabled or pipeline is running', () => {
    const setYamlJsonObject = vi.fn();
    const { Wrapper: DisabledWrapper } = makeWrapper({ disabled: true, setYamlJsonObject });
    const disabledHook = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1' }), { wrapper: DisabledWrapper });

    act(() => {
      disabledHook.result.current.onChangeCode('id: node_1\ntype: printer\nfinal_message: nope\n');
    });
    expect(setYamlJsonObject).not.toHaveBeenCalled();

    const { Wrapper: RunningWrapper } = makeWrapper({ isRunningPipeline: true, setYamlJsonObject });
    const runningHook = renderHook(() => useNodeYamlEditor({ nodeId: 'node_1' }), { wrapper: RunningWrapper });

    act(() => {
      runningHook.result.current.onChangeCode('id: node_1\ntype: printer\nfinal_message: nope\n');
    });
    expect(setYamlJsonObject).not.toHaveBeenCalled();
  });
});
