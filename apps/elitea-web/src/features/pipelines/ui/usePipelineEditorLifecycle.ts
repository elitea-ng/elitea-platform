import { useCallback, useEffect, useMemo, useRef } from 'react';

import { load as loadYaml } from 'js-yaml';

import { pipelineCreationSchema } from '@/entities/application-form';
import { useGetApplicationVersionDetail } from '@/shared/api/generated/applications/applications';
import { usePublicApplicationLatest } from '@/shared/api/publicApplicationLatest';
import type { ApplicationCreatedResponse, ApplicationVersionDetail } from '@/shared/api/generated/model';
import { ChatParticipantType } from '@/shared/lib/chat';

import { doLayout } from '../lib/flow-editor/helpers/layout.helpers';
import * as ParsePipelineHelpers from '../lib/flow-editor/helpers/parsePipeline.helpers';
import type { YamlPipelineDocument } from '../lib/flow-editor/helpers/pipelineFlow.types';
import type { FlowEdge, FlowNode } from '../lib/flow-editor/reactFlowTypes';
import type { usePipelineEditorCreate } from '../lib/usePipelineEditorCreate';
import { usePipelineEditorStore } from '../model/pipelineEditorStore';
import { usePipelineYamlStore } from '../model/pipelineYamlStore';
import { wireId, type EntityId, type VersionId } from '@elitea/client-core/ids';

/**
 * `PipelineEditor.jsx`'s top-level `useEffect`/data-fetching plumbing,
 * split into small named hooks — one component owning all of it blows past
 * §3.5's cyclomatic-complexity budget (12) by roughly 4x. Matches this
 * batch's own established precedent for exactly this situation
 * (`ui/useFlowEditorLifecycle.ts`, sibling unit A2k's split of
 * `FlowEditor.jsx`'s seven effects; `pages/pipelines/lib/
 * useEditPipelineData.ts`, unit A2m's split of `EditPipeline.tsx`'s fetch
 * logic). See `PipelineEditor.tsx`'s own module doc comment for the
 * zustand-store ownership rationale these hooks write into.
 *
 * **Adversarial-review fix (Wave-2 A2 cluster `A2-flow-editor-core-ui`):**
 * `usePipelineVersionSync` previously called `initPipelineYaml` without ever
 * calling `setLayoutVersion`, leaving `pipelineYamlStore`'s `layoutVersion`
 * field at whatever the PREVIOUS pipeline opened in this browser session left
 * it (or its module-level initial `undefined` for the first pipeline of the
 * session) — a session-global leak, not a per-pipeline value. Two concrete
 * bugs followed: the first pipeline opened per session was always
 * force-relaid-out (silently discarding its saved node positions) even when
 * its OWN `layout_version` already matched `FlowEditorConstants.
 * LAYOUT_VERSION`; and a genuinely-stale second pipeline opened afterward
 * would skip the migration entirely because it inherited the first
 * pipeline's now-current `layoutVersion`. Fixed by calling `setLayoutVersion
 * (readSavedLayoutVersion(versionDetails.pipeline_settings))` in the SAME
 * effect/guard as `initPipelineYaml`, so the store's `layoutVersion` always
 * reflects the pipeline actually being loaded. See `readSavedLayoutVersion`'s
 * own doc comment for the baseline citation.
 */

/** `pipeline_settings.nodes` — a permissive `Record<string, unknown>` on the wire (`PipelineSettings` zod schema). Narrowed defensively (array check only) since it is only ever fed to `doLayout`'s optional "previously measured heights" hint, which itself falls back safely per-node when a match isn't found. */
function readSavedNodes(pipelineSettings: Readonly<Record<string, unknown>> | undefined): readonly FlowNode[] {
  const nodes = pipelineSettings?.nodes;
  return Array.isArray(nodes) ? (nodes as readonly FlowNode[]) : [];
}

/**
 * `pipeline_settings.layout_version` — same permissive wire shape as
 * {@link readSavedNodes}, narrowed to a string. Baseline (`pages/NewChat/
 * PipelineEditor.jsx:390-392`) extracts this SAME field
 * (`versionDetails.version_details?.pipeline_settings?.layout_version ||
 * versionDetails.pipeline_settings?.layout_version`, no further fallback —
 * `undefined` when missing) and threads it straight into the SAME
 * `initThePipeline` dispatch this function's own `initPipelineYaml`/
 * `setLayoutVersion` calls replace (`slices/pipeline.js:28-35`:
 * `state.layout_version = layout_version`). `setLayoutVersion`'s signature
 * (`../model/pipelineYamlStore.ts`, sibling unit A2n, outside this file's
 * scope) is `(version: string) => void`, not `string | undefined` — `''` is
 * used here instead of forwarding `undefined` verbatim. This is a
 * same-behaviour substitution, not a deviation: `pipelineYamlStore.ts`'s own
 * doc comment establishes `''`/`undefined` as already-interchangeable
 * "unset" sentinels for this exact field ("matching the baseline's `''`
 * initial value (never equal to a real version string, so the first
 * auto-relayout always fires)"), and the migration-effect check this value
 * ultimately feeds (`useFlowEditorLayoutVersionSync`'s `layoutVersion ===
 * currentLayoutVersion`) treats both identically — neither ever equals a
 * real version string like `FlowEditorConstants.LAYOUT_VERSION`.
 */
function readSavedLayoutVersion(pipelineSettings: Readonly<Record<string, unknown>> | undefined): string {
  const layoutVersion = pipelineSettings?.layout_version;
  return typeof layoutVersion === 'string' ? layoutVersion : '';
}

export interface UsePipelineVersionQueryArgs {
  readonly projectId: string | undefined;
  readonly pipelineId: string | number | undefined;
  readonly versionId: VersionId | undefined;
  readonly isVisible: boolean;
  readonly isCreateMode: boolean;
  readonly isPublishedPipeline: boolean;
  /** The public project is settled. Until it is, nothing is read: the entity may be the public one, and the private route is not its route. */
  readonly publicKnown?: boolean;
}

export interface UsePipelineVersionQueryResult {
  readonly versionDetails: ApplicationVersionDetail | undefined;
  readonly fetchError: unknown;
  readonly refetchPrivate: () => void;
}

/** Split out purely to keep `usePipelineVersionQuery`'s own branch count under the oxlint complexity budget. */
function isPrivateVersionQueryEnabled(args: UsePipelineVersionQueryArgs): boolean {
  const { isVisible, projectId, pipelineId, versionId, isCreateMode, isPublishedPipeline, publicKnown = true } = args;
  if (!isVisible || isCreateMode || isPublishedPipeline || !publicKnown) return false;
  return Boolean(projectId && pipelineId && versionId);
}

/** Split out purely to keep `usePipelineVersionQuery`'s own branch count under the oxlint complexity budget. */
function isPublicVersionQueryEnabled(args: UsePipelineVersionQueryArgs): boolean {
  const { isVisible, pipelineId, isCreateMode, isPublishedPipeline, publicKnown = true } = args;
  if (!isVisible || isCreateMode || !isPublishedPipeline || !publicKnown) return false;
  return Boolean(pipelineId);
}

/** Split out purely to keep `usePipelineVersionQuery`'s own branch count under the oxlint complexity budget. */
function selectVersionDetails(
  isPublishedPipeline: boolean,
  publicVersionDetails: ApplicationVersionDetail | undefined,
  privateVersionDetails: ApplicationVersionDetail | undefined,
): ApplicationVersionDetail | undefined {
  return isPublishedPipeline ? publicVersionDetails : privateVersionDetails;
}

/** `PipelineEditor.jsx:219-244` — fetch the pipeline's version detail from whichever of the two real endpoints applies (private vs. published-to-`public` project). */
export function usePipelineVersionQuery(args: UsePipelineVersionQueryArgs): UsePipelineVersionQueryResult {
  const { projectId, pipelineId, versionId, isPublishedPipeline } = args;

  const privateQuery = useGetApplicationVersionDetail(projectId ?? '', Number(pipelineId ?? 0), wireId(versionId ?? 0), {
    query: { enabled: isPrivateVersionQueryEnabled(args) },
  });
  // The newest published version: a published version has the name its publisher chose, not a fixed one.
  const publicQuery = usePublicApplicationLatest(pipelineId === undefined ? undefined : Number(pipelineId), isPublicVersionQueryEnabled(args));

  const publicVersionDetails = publicQuery.data?.version_details;
  const privateVersionDetails = privateQuery.data?.data as ApplicationVersionDetail | undefined;
  const versionDetails = selectVersionDetails(isPublishedPipeline, publicVersionDetails, privateVersionDetails);
  const fetchError = isPublishedPipeline ? publicQuery.error : privateQuery.error;

  const refetchPrivate = useCallback(() => {
    void privateQuery.refetch();
  }, [privateQuery]);

  return { versionDetails, fetchError, refetchPrivate };
}

export interface UsePipelineIdentityResetArgs {
  readonly isCreateMode: boolean;
  readonly pipelineEntityId: EntityId | undefined;
  readonly onReset: () => void;
}

/** `PipelineEditor.jsx:192-210` — reset local dirty/tab state and both zustand stores whenever the create-mode flag or the pipeline identity changes. */
export function usePipelineIdentityReset({ isCreateMode, pipelineEntityId, onReset }: UsePipelineIdentityResetArgs): void {
  useEffect(() => {
    onReset();
    usePipelineYamlStore.getState().resetPipelineYaml();
    usePipelineEditorStore.getState().resetPipelineEditor();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isCreateMode, pipelineEntityId]);
}

export interface UsePipelineVersionSyncArgs {
  readonly isCreateMode: boolean;
  readonly versionDetails: ApplicationVersionDetail | undefined;
  readonly versionId: VersionId | undefined;
}

/** `PipelineEditor.jsx:345-405` — parse the loaded version's `instructions` YAML, lay out the graph (using any previously-saved node positions), and push both into the zustand stores. Guarded against re-initializing on an unchanged `instructions` string (baseline comment: prevents toolkit-association refetches, which only touch `tools[]`, from clobbering in-progress flow-editor edits). */
export function usePipelineVersionSync({ isCreateMode, versionDetails, versionId }: UsePipelineVersionSyncArgs): void {
  const lastInitializedInstructionsRef = useRef<string | null>(null);

  useEffect(() => {
    if (isCreateMode || !versionDetails?.id) return;
    if (String(versionDetails.id) !== String(versionId)) return;

    const instructions = versionDetails.instructions ?? '';
    if (instructions === lastInitializedInstructionsRef.current) return;
    lastInitializedInstructionsRef.current = instructions;

    let parsedYamlJson: YamlPipelineDocument | undefined;
    try {
      parsedYamlJson = loadYaml(instructions) as YamlPipelineDocument | undefined;
    } catch {
      return;
    }

    const { nodes: parsedNodes, edges: parsedEdges } = ParsePipelineHelpers.parseYaml(parsedYamlJson);
    const savedNodes = readSavedNodes(versionDetails.pipeline_settings);
    // `FlowGraphNode`/`FlowGraphEdge` (A2c, structural) are a wider struct
    // than `@xyflow/react`'s `Node`/`Edge` generics (`reactFlowTypes.ts`'s
    // own doc comment: "still structurally compatible... wherever this
    // file's types are passed into A2c's helpers"), so the reverse
    // direction here is the same structural assignment, made explicit.
    const { nodes, edges } = doLayout({
      nodes: parsedNodes as unknown as readonly FlowNode[],
      edges: parsedEdges as unknown as readonly FlowEdge[],
      flowNodes: savedNodes,
    });

    usePipelineYamlStore.getState().initPipelineYaml({
      yamlCode: instructions,
      yamlJsonObject: parsedYamlJson ?? {},
    });
    // Forward THIS pipeline's own saved layout version on every load — the store is a
    // session-wide singleton, so without this the migration effect it feeds
    // (`useFlowEditorLayoutVersionSync`) would compare against whatever the PREVIOUSLY
    // opened pipeline (if any) left behind, instead of this pipeline's real value.
    usePipelineYamlStore.getState().setLayoutVersion(readSavedLayoutVersion(versionDetails.pipeline_settings));
    usePipelineEditorStore.getState().resetPipelineEditor();
    usePipelineEditorStore.getState().setNodes(nodes);
    usePipelineEditorStore.getState().setEdges(edges);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isCreateMode, versionDetails, versionId]);
}

export interface PipelineEditorHandleLike {
  readonly onRcvAgentEvent: (event: unknown) => void;
  readonly deleteAllRunNodes: () => void;
  readonly onStopRun: (isChat: boolean) => void;
}

export interface UsePipelineEditorHandleArgs<TEditorPanelHandle extends { readonly onRcvAgentEvent: (event: unknown) => void; readonly deleteAllRunNodes: () => void; readonly onStopRun: () => void }> {
  readonly editorPanelRef: { readonly current: TEditorPanelHandle | null };
  readonly pipelineId: string | number | undefined;
  readonly activeParticipantId: string | number | undefined;
  readonly stopRunOnNodeStop: ((stop: boolean) => void) | undefined;
}

/** `PipelineEditor.jsx:156-186` — the three imperative-ref callbacks exposed to the chat host, extracted purely to keep `PipelineEditor` under the complexity budget. */
export function usePipelineEditorHandle<TEditorPanelHandle extends { readonly onRcvAgentEvent: (event: unknown) => void; readonly deleteAllRunNodes: () => void; readonly onStopRun: () => void }>({
  editorPanelRef,
  pipelineId,
  activeParticipantId,
  stopRunOnNodeStop,
}: UsePipelineEditorHandleArgs<TEditorPanelHandle>): PipelineEditorHandleLike {
  const onRcvAgentEvent = useCallback(
    (event: unknown) => {
      if (pipelineId !== undefined && activeParticipantId === pipelineId) {
        editorPanelRef.current?.onRcvAgentEvent(event);
      }
    },
    [editorPanelRef, pipelineId, activeParticipantId],
  );
  const deleteAllRunNodes = useCallback(() => {
    editorPanelRef.current?.deleteAllRunNodes();
  }, [editorPanelRef]);
  const onStopRun = useCallback(
    (isChat: boolean) => {
      if (isChat) editorPanelRef.current?.onStopRun();
      else stopRunOnNodeStop?.(true);
    },
    [editorPanelRef, stopRunOnNodeStop],
  );

  return useMemo(() => ({ onRcvAgentEvent, deleteAllRunNodes, onStopRun }), [onRcvAgentEvent, deleteAllRunNodes, onStopRun]);
}

export interface UsePipelineEditorActionsArgs {
  readonly isCreateMode: boolean;
  readonly pipelineEntityId: EntityId | undefined;
  readonly create: ReturnType<typeof usePipelineEditorCreate>;
  readonly onPipelineCreated: ((result: ApplicationCreatedResponse) => void) | undefined;
  readonly onPipelineSaved: ((savedFormData: unknown) => void) | undefined;
  readonly onAttachmentToolChange: ((pipelineId: string | number | undefined) => void) | undefined;
  readonly refetchPrivate: () => void;
  readonly setIsDirty: (dirty: boolean) => void;
  readonly setIsYamlDirty: (dirty: boolean) => void;
}

export interface UsePipelineEditorActionsResult {
  readonly canSaveCreate: boolean;
  readonly handleCreateSubmit: () => Promise<void>;
  readonly handleDiscard: () => void;
  readonly handleSaveSuccess: (savedFormData: unknown) => void;
  readonly handleAttachmentToolChange: () => void;
}

/** `PipelineEditor.jsx:253-271,411-448` — the create-submit/discard/save-success/attachment-tool-change handlers, extracted purely to keep `PipelineEditor` under the complexity budget. */
export function usePipelineEditorActions({
  isCreateMode,
  pipelineEntityId,
  create,
  onPipelineCreated,
  onPipelineSaved,
  onAttachmentToolChange,
  refetchPrivate,
  setIsDirty,
  setIsYamlDirty,
}: UsePipelineEditorActionsArgs): UsePipelineEditorActionsResult {
  const handlePipelineCreated = useCallback(
    (result: ApplicationCreatedResponse) => {
      onPipelineCreated?.({ participantType: ChatParticipantType.Pipelines, ...result } as ApplicationCreatedResponse);
    },
    [onPipelineCreated],
  );

  const handleCreateSubmit = useCallback(async () => {
    const result = await create.submit();
    if (result) handlePipelineCreated(result);
  }, [create, handlePipelineCreated]);

  const handleDiscard = useCallback(() => {
    setIsDirty(false);
    setIsYamlDirty(false);
    usePipelineYamlStore.getState().resetPipelineYaml();
    usePipelineEditorStore.getState().resetPipelineEditor();
  }, [setIsDirty, setIsYamlDirty]);

  const handleSaveSuccess = useCallback(
    (savedFormData: unknown) => {
      setIsDirty(false);
      setIsYamlDirty(false);
      onAttachmentToolChange?.(pipelineEntityId);
      onPipelineSaved?.(savedFormData);
    },
    [onAttachmentToolChange, onPipelineSaved, pipelineEntityId, setIsDirty, setIsYamlDirty],
  );

  const handleAttachmentToolChange = useCallback(() => {
    onAttachmentToolChange?.(pipelineEntityId);
    if (!isCreateMode) refetchPrivate();
  }, [isCreateMode, onAttachmentToolChange, pipelineEntityId, refetchPrivate]);

  const canSaveCreate = useMemo(() => pipelineCreationSchema.safeParse(create.values).success, [create.values]);

  return { canSaveCreate, handleCreateSubmit, handleDiscard, handleSaveSuccess, handleAttachmentToolChange };
}

function noopConversationStartersSync(_onChange: ((starters: readonly string[]) => void) | undefined): void {
  // No-op default — see `PipelineEditorDeps.useConversationStartersSync`'s doc comment.
}

/** `useConversationStartersSync ?? noop`, called unconditionally — extracted purely to keep `PipelineEditor`'s own branch count under the oxlint complexity budget (the `??` resolution itself, not the rules-of-hooks shape, which is unchanged: still exactly one hook call per render). */
export function usePipelineConversationStartersSync(
  useConversationStartersSync: ((onChange: ((starters: readonly string[]) => void) | undefined) => void) | undefined,
  onConversationStartersChange: ((starters: readonly string[]) => void) | undefined,
): void {
  const useSync = useConversationStartersSync ?? noopConversationStartersSync;
  useSync(onConversationStartersChange);
}
