import { useCallback, useEffect, useMemo, useRef } from 'react';

import type { ApplicationVersionDetail } from '@/shared/api/generated/model';

import { useGetToolkitNameFromSchema } from '../lib/flow-editor/hooks/useGetToolkitNameFromSchema';
import { useToolkitTypeSchemas } from '../lib/flow-editor/hooks/useToolkitTypeSchemas';
import { diffAttachments } from '../lib/tool-picker/attachmentDiff.helpers';
import { reconcileAttachments } from '../lib/tool-picker/attachmentReconcile.helpers';
import { toAttachmentEntries, toNodeToolRows } from '../lib/tool-picker/attachmentSeed.helpers';
import type { GetToolkitNameFn, PickerToolEntry } from '../lib/tool-picker/toolPicker.types';
import { useApplyPipelineAttachments } from '../lib/tool-picker/useApplyPipelineAttachments';
import { usePipelineAttachmentsStore } from './pipelineAttachmentsStore';
import { usePipelineYamlStore } from './pipelineYamlStore';

/** @public What the pipeline editor page reads off its attachments. */
export interface PipelineAttachmentsPlane {
  /** The attachments in the `version_details.tools` shape the nodes read. */
  readonly nodeToolRows: readonly unknown[];
  /** A node picked or dropped a tool since the version was loaded or saved. */
  readonly isDirty: boolean;
  /** The last attach or relation failure. */
  readonly error: string | undefined;
  readonly clearError: () => void;
  /**
   * Applies the attachments to the version's relations; `false` when a relation write failed, and
   * then the version itself must not be saved. Idempotent, so a failed Save can be retried.
   */
  readonly apply: (applicationId: number, versionId: number) => Promise<boolean>;
}

/**
 * Reconciles the attachments with the nodes after every YAML change (a node deleted, a toolkit cleared,
 * a YAML edit): a tool no node uses any more is dropped, and a toolkit's `selected_tools` follows the
 * tools its nodes call (issue 3545). Subscribed to the YAML store, not to the attachments: a pick writes
 * the attachment and then the node, and a reconcile between the two would drop the new attachment.
 */
function useReconcileOnYamlChange(getToolkitName: GetToolkitNameFn): void {
  useEffect(() => {
    const run = (): void => {
      const state = usePipelineAttachmentsStore.getState();
      if (!state.active) return;
      const next = reconcileWithYaml(state.tools, state.initialTools, getToolkitName);
      if (next !== state.tools) state.setTools(next);
    };
    run();
    return usePipelineYamlStore.subscribe(run);
  }, [getToolkitName]);
}

function reconcileWithYaml(
  tools: readonly PickerToolEntry[],
  initialTools: readonly PickerToolEntry[],
  getToolkitName: GetToolkitNameFn,
): readonly PickerToolEntry[] {
  const yaml = usePipelineYamlStore.getState();
  return reconcileAttachments({
    tools,
    initialTools,
    yamlJsonObject: yaml.yamlJsonObject,
    initialYamlJsonObject: yaml.initYamlJsonObject,
    getToolkitName,
  });
}

/**
 * Seeds the attachments the nodes pick from (issues 3541, 3545) with the version's stored tools, and
 * reseeds them when another version loads or a refetch brings new tools while nothing is unsaved.
 * Releases the plane on unmount, so the chat editor's pickers offer attached tools only again.
 */
function useSeedAttachments(activeVersion: ApplicationVersionDetail | undefined): void {
  const seededTools = useRef<unknown>(undefined);
  const versionKey = activeVersion?.id;
  const storedTools = activeVersion?.tools;

  useEffect(() => {
    if (versionKey === undefined) return;
    const state = usePipelineAttachmentsStore.getState();
    const otherVersion = state.versionKey !== versionKey;
    const refetched = seededTools.current !== storedTools && !diffAttachments(state.initialTools, state.tools).hasChanges;
    if (!otherVersion && !refetched) return;
    seededTools.current = storedTools;
    state.seed(versionKey, toAttachmentEntries(storedTools));
  }, [versionKey, storedTools]);

  useEffect(() => () => usePipelineAttachmentsStore.getState().deactivate(), []);
}

/** The pipeline editor page's half of the attachment plane (issues 3541, 3545). */
export function usePipelineAttachmentsPlane(
  activeVersion: ApplicationVersionDetail | undefined,
  projectId: string | undefined,
): PipelineAttachmentsPlane {
  useSeedAttachments(activeVersion);
  const tools = usePipelineAttachmentsStore((state) => state.tools);
  const initialTools = usePipelineAttachmentsStore((state) => state.initialTools);
  const error = usePipelineAttachmentsStore((state) => state.error);
  const setError = usePipelineAttachmentsStore((state) => state.setError);
  const { toolkitTypeSchemas } = useToolkitTypeSchemas(projectId);
  const { getToolkitNameFromSchema } = useGetToolkitNameFromSchema(toolkitTypeSchemas);
  const { applyAttachments } = useApplyPipelineAttachments({ projectId, onError: setError });
  useReconcileOnYamlChange(getToolkitNameFromSchema);

  const apply = useCallback(
    async (applicationId: number, versionId: number): Promise<boolean> => {
      const state = usePipelineAttachmentsStore.getState();
      // Reconciled once more against the YAML being saved, so Save never stores a tool no node uses.
      const current = reconcileWithYaml(state.tools, state.initialTools, getToolkitNameFromSchema);
      state.setError(undefined);
      const result = await applyAttachments({ applicationId, versionId, initialTools: state.initialTools, tools: current });
      if (result === false) return false;
      usePipelineAttachmentsStore.getState().markSaved(result.tools);
      return true;
    },
    [applyAttachments, getToolkitNameFromSchema],
  );

  const clearError = useCallback(() => setError(undefined), [setError]);
  const nodeToolRows = useMemo(() => toNodeToolRows(tools), [tools]);
  const isDirty = useMemo(() => diffAttachments(initialTools, tools).hasChanges, [initialTools, tools]);

  return useMemo(() => ({ nodeToolRows, isDirty, error, clearError, apply }), [nodeToolRows, isDirty, error, clearError, apply]);
}
