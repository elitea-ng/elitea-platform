import { EditorState, type Extension } from '@codemirror/state';
import { EditorView } from '@codemirror/view';
import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import { ISSUE_2928_PASTE } from '@/shared/lib/legacyPipelineYaml.fixtures';

import { useLegacyYamlPaste } from './useLegacyYamlPaste';

const views: EditorView[] = [];

afterEach(() => {
  for (const view of views.splice(0)) view.destroy();
});

function editorWith(extension: Extension): EditorView {
  const view = new EditorView({ state: EditorState.create({ doc: '', extensions: extension }), parent: document.body });
  views.push(view);
  return view;
}

function paste(view: EditorView, text: string): void {
  view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text }, userEvent: 'input.paste' });
}

describe('useLegacyYamlPaste (issue 2930)', () => {
  it('converts a pasted legacy pipeline in the editor and reports what changed', async () => {
    const { result } = renderHook(() => useLegacyYamlPaste());
    const view = editorWith(result.current.extension);

    act(() => paste(view, ISSUE_2928_PASTE));

    await waitFor(() => expect(result.current.conversion?.status).toBe('converted'));
    expect(view.state.doc.toString()).toContain('- id: LLM1');
    expect(view.state.doc.toString()).not.toContain('LLM 1');
  });

  it('Undo conversion puts back the text exactly as pasted', async () => {
    const { result } = renderHook(() => useLegacyYamlPaste());
    const view = editorWith(result.current.extension);
    act(() => paste(view, ISSUE_2928_PASTE));
    await waitFor(() => expect(result.current.conversion?.status).toBe('converted'));

    act(() => result.current.undo());

    expect(view.state.doc.toString()).toBe(ISSUE_2928_PASTE);
    expect(result.current.conversion).toBeUndefined();
  });

  it('leaves typing alone: an id typed with a space is not renamed under the cursor', async () => {
    const { result } = renderHook(() => useLegacyYamlPaste());
    const view = editorWith(result.current.extension);

    act(() => view.dispatch({ changes: { from: 0, insert: ISSUE_2928_PASTE }, userEvent: 'input.type' }));
    await new Promise((resolve) => setTimeout(resolve, 10));

    expect(view.state.doc.toString()).toBe(ISSUE_2928_PASTE);
    expect(result.current.conversion).toBeUndefined();
  });

  it('a refused conversion keeps the pasted text and says why', async () => {
    const { result } = renderHook(() => useLegacyYamlPaste());
    const view = editorWith(result.current.extension);
    const colliding = 'nodes:\n  - id: LLM 1\n    type: llm\n  - id: LLM1\n    type: llm\n';

    act(() => paste(view, colliding));

    await waitFor(() => expect(result.current.conversion).toMatchObject({ status: 'refused', refusal: { kind: 'idCollision' } }));
    expect(view.state.doc.toString()).toBe(colliding);
  });

  it('a native pipeline pastes as is, with no notice', async () => {
    const { result } = renderHook(() => useLegacyYamlPaste());
    const view = editorWith(result.current.extension);
    const native = 'entry_point: LLM_1\nnodes:\n  - id: LLM_1\n    type: llm\n';

    act(() => paste(view, native));
    await new Promise((resolve) => setTimeout(resolve, 10));

    expect(view.state.doc.toString()).toBe(native);
    expect(result.current.conversion).toBeUndefined();
  });
});
