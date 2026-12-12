/**
 * The pipeline editor's attachments as FORM state (issues 3541, 3545): the
 * toolkits, MCPs, agents and pipelines the nodes pick, and the set the version
 * had when it was loaded or last saved.
 *
 * A node pick adds an entry here at once (`usePipelineToolAttachments`'s
 * `addToolWithNode`). Nothing is dropped on an edit: the plane matches the
 * entries to the live YAML when it reads them, and Save attaches before the
 * version PUT and detaches after it (`usePipelineAttachmentsPlane`). Discard puts `initialTools` back
 * (`resetPipelineDraft`).
 *
 * A singleton beside `pipelineYamlStore`/`pipelineEditorStore`, for the same
 * reason: the nodes that write it sit under `ReactFlow`'s node renderer, four
 * components below the page that saves it. `active` is set only while the
 * pipeline editor page holds the plane; the chat editor and the create page
 * never set it, so their pickers keep offering attached tools only.
 */
import { create, type StoreApi, type UseBoundStore } from 'zustand';

import type { PickerToolEntry } from '../lib/tool-picker/toolPicker.types';

export interface PipelineAttachmentsState {
  readonly active: boolean;
  /** The version the tools were seeded from; a different one reseeds even with unsaved picks. */
  readonly versionKey: string | undefined;
  readonly tools: readonly PickerToolEntry[];
  readonly initialTools: readonly PickerToolEntry[];
  /** The last attach or apply failure, for the page's alert. */
  readonly error: string | undefined;
  readonly seed: (versionKey: string, tools: readonly PickerToolEntry[]) => void;
  readonly setTools: (tools: readonly PickerToolEntry[]) => void;
  /** After a relation write: what is attached now is the new baseline. */
  readonly markApplied: (tools: readonly PickerToolEntry[]) => void;
  readonly reset: () => void;
  readonly setError: (error: string | undefined) => void;
  readonly deactivate: () => void;
}

type PipelineAttachmentsStore = UseBoundStore<StoreApi<PipelineAttachmentsState>>;

const EMPTY: readonly PickerToolEntry[] = [];

function createPipelineAttachmentsStore(): PipelineAttachmentsStore {
  return create<PipelineAttachmentsState>((set, get) => ({
    active: false,
    versionKey: undefined,
    tools: EMPTY,
    initialTools: EMPTY,
    error: undefined,
    seed: (versionKey, tools) => set({ active: true, versionKey, tools, initialTools: tools, error: undefined }),
    setTools: (tools) => set({ tools }),
    markApplied: (tools) => set({ tools, initialTools: tools }),
    reset: () => set({ tools: get().initialTools, error: undefined }),
    setError: (error) => set({ error }),
    deactivate: () => set({ active: false, versionKey: undefined, tools: EMPTY, initialTools: EMPTY, error: undefined }),
  }));
}

let instance: PipelineAttachmentsStore | undefined;

function resolveStore(): PipelineAttachmentsStore {
  instance ??= createPipelineAttachmentsStore();
  return instance;
}

function usePipelineAttachmentsStoreHook<T>(selector: (state: PipelineAttachmentsState) => T): T {
  return resolveStore()(selector);
}

/** The lazily-constructed singleton, with the hook + getState surface the two sibling stores have. */
export const usePipelineAttachmentsStore = Object.assign(usePipelineAttachmentsStoreHook, {
  getState: (): PipelineAttachmentsState => resolveStore().getState(),
});
