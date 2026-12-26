import { act, renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';

import { usePublishSelectedNodeIds, useSelectedNodeIds } from '../model/flowNodeSelectorStore';
import { usePipelineYamlStore } from '../model/pipelineYamlStore';
import { usePipelineDraftEditor } from './pipelineDraftBridge';

const applyPipelineDraftToEditor = (text: string): boolean => renderHook(() => usePipelineDraftEditor()).result.current.apply(text);

const SAVED = 'state:\n  input: str\nentry_point: a\nnodes:\n  - id: a\n    type: llm\n    transition: END\n';
const DRAFT = 'state:\n  input: str\nentry_point: a\nnodes:\n  - id: a\n    type: code\n    code: print(1)\n    transition: END\n';

beforeEach(() => {
  usePipelineYamlStore.setState({ yamlCode: SAVED, initYamlCode: SAVED, yamlJsonObject: {}, initYamlJsonObject: {}, resetFlag: false });
});

describe('applyPipelineDraftToEditor', () => {
  it('writes the draft into the unsaved buffer and leaves the saved snapshot alone', () => {
    expect(applyPipelineDraftToEditor(DRAFT)).toBe(true);
    const state = usePipelineYamlStore.getState();
    expect(state.yamlCode).toBe(DRAFT);
    expect(state.initYamlCode).toBe(SAVED);
    expect(state.resetFlag).toBe(true);
    expect(state.yamlJsonObject).toMatchObject({ nodes: [{ id: 'a', type: 'code' }] });
  });

  it('shows the draft as an unsaved edit, and Discard (a reset) returns to the saved text', () => {
    applyPipelineDraftToEditor(DRAFT);
    const { result } = renderHook(() => usePipelineDraftEditor());
    expect(result.current.hasUnsavedEdits).toBe(true);
    act(() => usePipelineYamlStore.getState().resetPipelineYaml());
    expect(usePipelineYamlStore.getState().yamlCode).toBe(SAVED);
    expect(renderHook(() => usePipelineDraftEditor()).result.current.hasUnsavedEdits).toBe(false);
  });

  it('refuses text that is not a pipeline and leaves the buffer as it was', () => {
    expect(applyPipelineDraftToEditor('nodes: [unclosed')).toBe(false);
    const state = usePipelineYamlStore.getState();
    expect(state.yamlCode).toBe(SAVED);
    expect(state.resetFlag).toBe(false);
  });
});

describe('usePipelineDraftEditor', () => {
  it('reports no unsaved edits for an untouched buffer', () => {
    expect(renderHook(() => usePipelineDraftEditor()).result.current.hasUnsavedEdits).toBe(false);
  });

  it.each([
    ['a comment', `${SAVED}# a comment\n`],
    ['the layout', SAVED.replace('state:\n  input: str', 'state:\n    input:   str')],
    ['only the last newline', SAVED.replace(/\n$/, '')],
  ])('counts %s as an unsaved edit, because Apply would drop it', (_name, edited) => {
    usePipelineYamlStore.setState({ yamlCode: edited });
    expect(renderHook(() => usePipelineDraftEditor()).result.current.hasUnsavedEdits).toBe(true);
  });
});

describe('the selection the flow editor publishes', () => {
  it('is readable while the canvas is mounted and cleared when it unmounts', () => {
    const ids = ['n1', 'n2'];
    const canvas = renderHook(() => usePublishSelectedNodeIds(ids));
    const reader = renderHook(() => useSelectedNodeIds());
    expect(reader.result.current).toEqual(['n1', 'n2']);
    canvas.unmount();
    reader.rerender();
    expect(reader.result.current).toEqual([]);
  });
});
