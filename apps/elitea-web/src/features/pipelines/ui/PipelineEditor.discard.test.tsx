/**
 * Issue 2928, in the chat pipeline editor: while the YAML holds an unsaved
 * edit that cannot be saved, Discard is enabled and reverts it.
 *
 * The editor used to know the YAML was unsaved only through a flag the YAML
 * panel set while mounted, and which a save that did not carry the YAML
 * cleared. With the panel unmounted (the Configuration tab open) or after
 * such a save, the edit was still in the store but Save and Discard were both
 * disabled, and closing warned about unsaved changes nobody could act on.
 */
import { act, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { ISSUE_2928_PASTE } from '@/shared/lib/legacyPipelineYaml.fixtures';

import { createTestQueryClient, renderWithRouterAndProject } from '../__tests__/testUtils';
import { usePipelineYamlStore } from '../model/pipelineYamlStore';
import type { PipelineEditorDeps, PipelineEditorShellProps } from './PipelineEditor';
import { PipelineEditor } from './PipelineEditor';

const STORED = 'entry_point: LLM_1\nnodes:\n  - id: LLM_1\n    type: llm\n    transition: END\n';

interface Captured {
  shell: PipelineEditorShellProps | undefined;
}

function buildDeps(captured: Captured): PipelineEditorDeps {
  return {
    onSaveVersion: vi.fn(),
    renderShell: (props: PipelineEditorShellProps) => {
      captured.shell = props;
      return <div data-testid="shell-save-button">{props.saveButton}</div>;
    },
  };
}

function saveButton(container: HTMLElement): HTMLButtonElement | null {
  return container.querySelector<HTMLButtonElement>('[data-testid="pipeline-save-button"]');
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  usePipelineYamlStore.getState().initPipelineYaml({ yamlCode: STORED, yamlJsonObject: {} });
});

afterEach(() => {
  resetGeneratedClient();
  usePipelineYamlStore.getState().initPipelineYaml({ yamlCode: '', yamlJsonObject: {} });
});

describe('PipelineEditor in chat: Discard while the YAML is unsaved (issue 2928)', () => {
  it('reports the unsaved YAML, keeps Save disabled for a graph the runtime refuses, and Discard reverts it', async () => {
    const captured: Captured = { shell: undefined };
    const { container } = renderWithRouterAndProject(
      <PipelineEditor pipeline={{ id: 'p1', entity_meta: { id: 'p1' }, entity_settings: { version_id: 'v1' } }} isVisible={false} isCreateMode={false} deps={buildDeps(captured)} />,
      'proj1',
      createTestQueryClient(),
      '/chat',
    );
    await waitFor(() => expect(captured.shell).toBeDefined());

    // The legacy YAML from the issue, pasted without conversion: `LLM 1` is an id the runtime refuses.
    act(() => usePipelineYamlStore.getState().setYamlCode(ISSUE_2928_PASTE));

    await waitFor(() => expect(captured.shell?.isDirty).toBe(true));
    expect(saveButton(container)?.disabled).toBe(true);
    expect(captured.shell?.onDiscard).toBeDefined();

    act(() => captured.shell?.onDiscard?.());

    expect(usePipelineYamlStore.getState().yamlCode).toBe(STORED);
    await waitFor(() => expect(captured.shell?.isDirty).toBe(false));
  });

  it('a valid YAML edit arms Save as well as Discard', async () => {
    const captured: Captured = { shell: undefined };
    const { container } = renderWithRouterAndProject(
      <PipelineEditor pipeline={{ id: 'p1', entity_meta: { id: 'p1' }, entity_settings: { version_id: 'v1' } }} isVisible={false} isCreateMode={false} deps={buildDeps(captured)} />,
      'proj1',
      createTestQueryClient(),
      '/chat',
    );
    await waitFor(() => expect(captured.shell).toBeDefined());

    act(() => usePipelineYamlStore.getState().setYamlCode(`${STORED.replace('transition: END', 'transition: LLM_2')}  - id: LLM_2\n    type: llm\n    transition: END\n`));

    await waitFor(() => expect(captured.shell?.isDirty).toBe(true));
    expect(saveButton(container)?.disabled).toBe(false);
  });
});
