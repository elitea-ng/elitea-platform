/**
 * The flow editor's "select this node" callback, for the Tools list beside it
 * (the #3783 follow-up): a "Used by" chip on a Tools entry selects that node on
 * the canvas, which opens its settings drawer, as a click on the node does.
 *
 * The canvas keeps its selection in `FlowEditor`'s own node state, and the
 * Tools list sits in the general pane, a sibling subtree reached through the
 * agents slice's `AgentToolsPanel` slot. The editor therefore publishes its
 * callback here while its canvas is shown (`useFlowEditorNodeSelection`), and
 * `PipelineAttachmentsList` hands it to each card. With no canvas shown (YAML
 * mode, the create page, the chat editor) the callback is `null` and the chips
 * stay plain labels rather than clickable chips that do nothing.
 *
 * R-S2 (no store at module scope): the same lazy singleton as
 * `pipelineEditorStore`.
 */
import { useEffect } from 'react';
import { create, type StoreApi, type UseBoundStore } from 'zustand';

export type FlowNodeSelector = (nodeId: string) => void;

interface FlowNodeSelectorState {
  readonly selectNode: FlowNodeSelector | null;
  /** The nodes selected on the canvas now, for the AI draft dialog (it sends them as the scope of a large pipeline). */
  readonly selectedNodeIds: readonly string[];
}

type FlowNodeSelectorStore = UseBoundStore<StoreApi<FlowNodeSelectorState>>;

let instance: FlowNodeSelectorStore | undefined;

function resolveStore(): FlowNodeSelectorStore {
  instance ??= create<FlowNodeSelectorState>(() => ({ selectNode: null, selectedNodeIds: [] }));
  return instance;
}

/** The mounted, visible flow editor's node selector, or `null` when no canvas is shown. */
export function useFlowNodeSelector(): FlowNodeSelector | null {
  return resolveStore()((state) => state.selectNode);
}

/**
 * Publishes `selector` while the caller is mounted. On cleanup it clears the
 * slot only if it still holds this caller's selector, so an editor that
 * unmounts after another one mounted does not withdraw the newer one.
 */
export function useRegisterFlowNodeSelector(selector: FlowNodeSelector | null): void {
  useEffect(() => {
    if (selector === null) return undefined;
    const store = resolveStore();
    store.setState({ selectNode: selector });
    return () => {
      if (store.getState().selectNode === selector) store.setState({ selectNode: null });
    };
  }, [selector]);
}

const sameIds = (left: readonly string[], right: readonly string[]): boolean => left.length === right.length && left.every((id, at) => id === right[at]);

/** Publishes the selected node ids while the caller is mounted; the list is cleared on unmount and only written when it changes. */
export function usePublishSelectedNodeIds(ids: readonly string[]): void {
  useEffect(() => {
    const store = resolveStore();
    if (!sameIds(store.getState().selectedNodeIds, ids)) store.setState({ selectedNodeIds: ids });
  }, [ids]);
  useEffect(
    () => () => {
      resolveStore().setState({ selectedNodeIds: [] });
    },
    [],
  );
}

/** The node ids selected on the canvas; empty when none is, or no canvas is mounted. */
export function useSelectedNodeIds(): readonly string[] {
  return resolveStore()((state) => state.selectedNodeIds);
}
