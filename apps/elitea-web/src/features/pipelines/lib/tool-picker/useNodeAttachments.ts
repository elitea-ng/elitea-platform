import { useCallback } from 'react';

import { usePipelineAttachmentsStore } from '../../model/pipelineAttachmentsStore';
import type { ApplicationListRow, PickerItem, PickerToolEntry, ToolkitListRow } from './toolPicker.types';
import { usePipelineToolAttachments } from './usePipelineToolAttachments';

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
  readonly setApplicationVersion: (applicationId: number, versionDetails: { readonly id: number; readonly icon_meta?: Readonly<Record<string, unknown>> | undefined }) => void;
}

/** The nodes' half of the pipeline attachment plane (issues 3541, 3545); edits form state only, Save applies it. */
export function useNodeAttachments(): NodeAttachments {
  const active = usePipelineAttachmentsStore((state) => state.active);
  const tools = usePipelineAttachmentsStore((state) => state.tools);
  const setTools = usePipelineAttachmentsStore((state) => state.setTools);
  const setError = usePipelineAttachmentsStore((state) => state.setError);
  const plane = usePipelineToolAttachments({ tools, onToolsChange: setTools, onError: setError });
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

/**
 * The Toolkit and MCP nodes' pick (issue 3541): with the plane active, any project toolkit can be
 * picked and is attached on the spot; otherwise the picker offers the attached ones only.
 */
export function useToolkitNodePick(
  onSelect: (source: PickerToolEntry | ToolkitListRow, toolkitName: string) => void,
  mcp: boolean,
): { readonly attachedOnly: boolean; readonly onSelect: (source: PickerToolEntry | ToolkitListRow, toolkitName: string) => void } {
  const { active, pickToolkit } = useNodeAttachments();
  const pick = useCallback(
    (source: PickerToolEntry | ToolkitListRow, toolkitName: string) => {
      if (!active) {
        onSelect(source, toolkitName);
        return;
      }
      void pickToolkit(source, { toolkitName, mcp }, () => onSelect(source, toolkitName));
    },
    [active, mcp, onSelect, pickToolkit],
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
  const onSelect = useCallback(
    (item: PickerItem<PickerToolEntry | ApplicationListRow>) => {
      if (!active) {
        writeNode(item.name);
        return;
      }
      void pickApplication(item.source, item.isAttached, (attached) => writeNode(attached.name ?? item.name));
    },
    [active, pickApplication, writeNode],
  );
  return { attachedOnly: !active, onSelect, onVersionChange: onVersionChange ?? (active ? setApplicationVersion : undefined) };
}
