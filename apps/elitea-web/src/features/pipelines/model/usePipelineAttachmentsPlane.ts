import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import type { ApplicationVersionDetail } from '@/shared/api/generated/model';

import { useGetToolkitNameFromSchema } from '../lib/flow-editor/hooks/useGetToolkitNameFromSchema';
import { useToolkitTypeSchemas } from '../lib/flow-editor/hooks/useToolkitTypeSchemas';
import { diffAttachments } from '../lib/tool-picker/attachmentDiff.helpers';
import { reconcileAttachments } from '../lib/tool-picker/attachmentReconcile.helpers';
import { toAttachmentEntries, toNodeToolRows } from '../lib/tool-picker/attachmentSeed.helpers';
import { widenAttachments } from '../lib/tool-picker/attachmentWiden.helpers';
import type { GetToolkitNameFn, PickerToolEntry } from '../lib/tool-picker/toolPicker.types';
import { useApplyPipelineAttachments } from '../lib/tool-picker/useApplyPipelineAttachments';
import { usePipelineAttachmentsStore } from './pipelineAttachmentsStore';
import { usePipelineYamlStore } from './pipelineYamlStore';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

/** @public What the pipeline editor page reads off its attachments. */
export interface PipelineAttachmentsPlane {
  /** The attachments in the `version_details.tools` shape the nodes read. */
  readonly nodeToolRows: readonly unknown[];
  /** The attachments differ from the version's, once matched to the nodes. */
  readonly isDirty: boolean;
  /** A relation write is in flight; Save waits for it. */
  readonly isApplying: boolean;
  /** The last attach or relation failure. */
  readonly error: string | undefined;
  readonly clearError: () => void;
  /**
   * The half of Save that runs before the version PUT: attaches what the nodes picked and detaches
   * nothing. `false` when a relation write failed, and then the version must not be saved. Idempotent,
   * so a failed Save can be retried.
   */
  readonly apply: (applicationId: AgentId, versionId: VersionId) => Promise<boolean>;
  /**
   * The half of Save that runs after the PUT succeeded: detaches what no node uses and narrows each
   * toolkit to the tools its nodes call. A failure leaves the version a superset of its graph, and the
   * next Save finishes it.
   */
  readonly settle: (applicationId: AgentId, versionId: VersionId) => Promise<boolean>;
}

/** The attachments matched to the nodes as they are now (issue 3545). Derived: the store keeps every pick. */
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
 * The attachments matched to the live YAML, recomputed on every YAML or pick change. Nothing is
 * dropped from the store on the way: a YAML edit that briefly names no tool (a `toolkit_name` typed
 * one character at a time) hides the attachment until a node names it again, and Save stores the
 * match of the YAML it saves.
 */
export function useReconciledTools(getToolkitName: GetToolkitNameFn): readonly PickerToolEntry[] {
  const tools = usePipelineAttachmentsStore((state) => state.tools);
  const initialTools = usePipelineAttachmentsStore((state) => state.initialTools);
  const yamlJsonObject = usePipelineYamlStore((state) => state.yamlJsonObject);
  const initYamlJsonObject = usePipelineYamlStore((state) => state.initYamlJsonObject);
  return useMemo(
    () =>
      reconcileAttachments({ tools, initialTools, yamlJsonObject, initialYamlJsonObject: initYamlJsonObject, getToolkitName }),
    [tools, initialTools, yamlJsonObject, initYamlJsonObject, getToolkitName],
  );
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
  const initialTools = usePipelineAttachmentsStore((state) => state.initialTools);
  const error = usePipelineAttachmentsStore((state) => state.error);
  const setError = usePipelineAttachmentsStore((state) => state.setError);
  const { toolkitTypeSchemas } = useToolkitTypeSchemas(projectId);
  const { getToolkitNameFromSchema } = useGetToolkitNameFromSchema(toolkitTypeSchemas);
  const { applyAttachments } = useApplyPipelineAttachments({ projectId, onError: setError });
  const reconciled = useReconciledTools(getToolkitNameFromSchema);
  const [isApplying, setIsApplying] = useState(false);

  const write = useCallback(
    async (applicationId: AgentId, versionId: VersionId, target: (current: readonly PickerToolEntry[]) => readonly PickerToolEntry[]) => {
      const state = usePipelineAttachmentsStore.getState();
      const current = reconcileWithYaml(state.tools, state.initialTools, getToolkitNameFromSchema);
      state.setError(undefined);
      setIsApplying(true);
      try {
        const result = await applyAttachments({ applicationId, versionId, initialTools: state.initialTools, tools: target(current) });
        if (result === false) return false;
        usePipelineAttachmentsStore.getState().markApplied(result.tools);
        return true;
      } finally {
        setIsApplying(false);
      }
    },
    [applyAttachments, getToolkitNameFromSchema],
  );

  const apply = useCallback(
    (applicationId: AgentId, versionId: VersionId) =>
      write(applicationId, versionId, (current) => widenAttachments(usePipelineAttachmentsStore.getState().initialTools, current)),
    [write],
  );
  const settle = useCallback(
    (applicationId: AgentId, versionId: VersionId) => write(applicationId, versionId, (current) => current),
    [write],
  );

  const clearError = useCallback(() => setError(undefined), [setError]);
  const nodeToolRows = useMemo(() => toNodeToolRows(reconciled), [reconciled]);
  const isDirty = useMemo(() => diffAttachments(initialTools, reconciled).hasChanges, [initialTools, reconciled]);

  return useMemo(
    () => ({ nodeToolRows, isDirty, isApplying, error, clearError, apply, settle }),
    [nodeToolRows, isDirty, isApplying, error, clearError, apply, settle],
  );
}
