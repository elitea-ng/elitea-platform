import { useCallback, useRef } from 'react';

import { usePipelineAttachmentsStore } from '../../model/pipelineAttachmentsStore';
import type { ApplicationListRow, PickerItem, PickerToolEntry, ToolkitListRow } from './toolPicker.types';
import { usePipelineToolAttachments } from './usePipelineToolAttachments';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

export interface NodeAttachments {
  /**
   * The pipeline editor page holds the attachment plane: a node picker lists every toolkit, MCP,
   * agent and pipeline of the project, and a pick attaches it (issue 3541). Elsewhere (the chat
   * editor, the create page) the pickers offer what the pipeline already has.
   */
  readonly active: boolean;
  /** Attaches the picked toolkit or MCP, then writes the node in the same render. */
  readonly pickToolkit: (
    source: PickerToolEntry | ToolkitListRow,
    options: { readonly toolkitName: string; readonly mcp: boolean },
    writeNode: (attached: PickerToolEntry) => void,
  ) => Promise<void>;
  /** Attaches the picked agent or pipeline (an attached one is reused), then writes the node. */
  readonly pickApplication: (
    source: PickerToolEntry | ApplicationListRow,
    isAttached: boolean,
    writeNode: (attached: PickerToolEntry) => void,
  ) => Promise<void>;
  /** The Agent node's version select: records the version Save attaches. */
  readonly setApplicationVersion: (applicationId: AgentId, versionDetails: { readonly id: VersionId; readonly icon_meta?: Readonly<Record<string, unknown>> | undefined }) => void;
}

const EMPTY: readonly PickerToolEntry[] = [];

function writeStoreTools(tools: readonly PickerToolEntry[]): void {
  usePipelineAttachmentsStore.getState().setTools(tools);
}

function reportError(message: string): void {
  usePipelineAttachmentsStore.getState().setError(message);
}

/**
 * The nodes' half of the pipeline attachment plane (issues 3541, 3545); edits form state only, Save applies it.
 * A node subscribes to `active` alone: the attachments are read from the store when a pick runs, so a
 * pick in one node neither re-renders the others nor builds on a list another node has already replaced.
 */
export function useNodeAttachments(): NodeAttachments {
  const active = usePipelineAttachmentsStore((state) => state.active);
  const plane = usePipelineToolAttachments({ tools: EMPTY, onToolsChange: writeStoreTools, onError: reportError, readTools: readStoreTools });
  const { prepareToolkitAttachment, prepareApplicationAttachment, addToolWithNode, setApplicationVersion } = plane;

  const pickToolkit = useCallback<NodeAttachments['pickToolkit']>(
    async (source, { toolkitName, mcp }, writeNode) => {
      const prepared = await prepareToolkitAttachment(source, { mcp, toolkitName });
      if (prepared) addToolWithNode(prepared, writeNode);
    },
    [addToolWithNode, prepareToolkitAttachment],
  );

  const pickApplication = useCallback<NodeAttachments['pickApplication']>(
    async (source, isAttached, writeNode) => {
      const prepared = isAttached ? (source as PickerToolEntry) : await prepareApplicationAttachment(source);
      if (prepared) addToolWithNode(prepared, writeNode);
    },
    [addToolWithNode, prepareApplicationAttachment],
  );

  return { active, pickToolkit, pickApplication, setApplicationVersion };
}

function readStoreTools(): readonly PickerToolEntry[] {
  return usePipelineAttachmentsStore.getState().tools;
}

/**
 * A node's write callback as of the latest render. A pick awaits a read of the toolkit or agent, and
 * the node's callback closes over the YAML of its render; calling the latest one writes the node into
 * the document as it is when the read returns, not as it was at the click.
 */
export function useLatestCallback<A extends unknown[]>(callback: (...args: A) => void): (...args: A) => void {
  const ref = useRef(callback);
  ref.current = callback;
  return useCallback((...args: A) => ref.current(...args), []);
}

/**
 * The Toolkit and MCP nodes' pick (issue 3541): with the plane active, any project toolkit can be
 * picked and is attached on the spot; otherwise the picker offers the attached ones only.
 */
export function useToolkitNodePick(
  onSelect: (source: PickerToolEntry | ToolkitListRow, toolkitName: string) => void,
  mcp: boolean,
): { readonly attachedOnly: boolean; readonly onSelect: (source: PickerToolEntry | ToolkitListRow, toolkitName: string) => void } {
  const { active, pickToolkit } = useNodeAttachments();
  const latestSelect = useLatestCallback(onSelect);
  const pick = useCallback(
    (source: PickerToolEntry | ToolkitListRow, toolkitName: string) => {
      if (!active) {
        latestSelect(source, toolkitName);
        return;
      }
      void pickToolkit(source, { toolkitName, mcp }, () => latestSelect(source, toolkitName));
    },
    [active, latestSelect, mcp, pickToolkit],
  );
  return { attachedOnly: !active, onSelect: pick };
}

/**
 * The Agent node's pick (issue 3541): with the plane active, any project agent or pipeline can be
 * picked; one not attached yet is attached (its default version) before the node names it, and the
 * version select records the version Save attaches.
 */
export function useAgentNodePick(
  writeNode: (toolName: string) => void,
  onVersionChange: NodeAttachments['setApplicationVersion'] | undefined,
): {
  readonly attachedOnly: boolean;
  readonly onSelect: (item: PickerItem<PickerToolEntry | ApplicationListRow>) => void;
  readonly onVersionChange: NodeAttachments['setApplicationVersion'] | undefined;
} {
  const { active, pickApplication, setApplicationVersion } = useNodeAttachments();
  const latestWrite = useLatestCallback(writeNode);
  const onSelect = useCallback(
    (item: PickerItem<PickerToolEntry | ApplicationListRow>) => {
      if (!active) {
        latestWrite(item.name);
        return;
      }
      void pickApplication(item.source, item.isAttached, (attached) => latestWrite(attached.name ?? item.name));
    },
    [active, latestWrite, pickApplication],
  );
  return { attachedOnly: !active, onSelect, onVersionChange: onVersionChange ?? (active ? setApplicationVersion : undefined) };
}

