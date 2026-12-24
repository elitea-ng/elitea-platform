/**
 * The EDIT-mode configuration form for a pipeline opened from a chat
 * conversation (#940 A12, ELITEA-0928).
 *
 * `PipelineEditor` asks for this through two deps that travel together and
 * that nothing in the chat composition root supplied before:
 * `renderConfigurationPanels` (the Configuration tab's body) and
 * `onSaveVersion` (what its Save button calls outside create mode). Passing
 * neither is what made "edit this pipeline participant" open an editor with a
 * title bar, a permanently-disabled Save, and an EMPTY Configuration tab —
 * `PipelineEditorParts.tsx` renders `deps.renderConfigurationPanels?.(…)` and
 * `disabled={!onSaveVersion}`, so both degraded silently.
 *
 * They are one hook because they share one piece of state. The panels own the
 * live field values; the save has to send them. Splitting them would mean two
 * copies of the draft, which is the shape that made the model picker and the
 * chat panel write into different stores on the standalone pipeline page (see
 * `pages/pipelines/lib/useEditPipelineConfigurationTabBridge.ts`'s own note on
 * that defect).
 *
 * WHAT IT COMPOSES, and why it is not a new form. `CreateAgentForm` with
 * `entityType="pipeline"` is the same component the baseline mounts for a
 * pipeline's configuration and the same one the standalone
 * `pages/pipelines/ui/EditPipelineConfigurationPanel.tsx` mounts — Name,
 * Description, Variables, Welcome Message, Chat starters and Advanced, with
 * the tag editor in its `tagsSlot`. `processes/` may import `features/agents`
 * and `features/pipelines` both, which is exactly why this wiring belongs at
 * this layer and not inside either slice (`no-sideways-features`).
 *
 * WHAT IT DELIBERATELY OMITS. The Tools panel. `ApplicationConfigurationLayout`
 * has a `tools` slot and this hook passes `null` into it: attaching a toolkit
 * is a relation write (`entity_tool_mapping`), not a version field, and the
 * version PUT this hook issues has no branch for `tools` at all (the same
 * reason `useEditPipelineConfigurationTabBridge` gives for keeping `tools` an
 * overlay). Rendering the panel here would offer a control whose changes Save
 * cannot persist — the dead-wiring shape this whole package exists to remove,
 * not add. The pipeline's own flow graph stays where it already is, on the
 * editor's Flow tab.
 *
 * `showInstructions={false}` is load-bearing rather than cosmetic: a
 * pipeline's `instructions` IS its YAML graph
 * (`usePipelineEditorCreate.ts`'s own comment), so a free-text field over it
 * lets prose replace a graph no runtime can then compile.
 */
import { parseObjectId } from '@elitea/client-core/ids';
import type { ReactNode } from 'react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import { AgentTagEditor, CreateAgentForm, applicationWriteHooks } from '@/features/agents';
import { usePipelineGraphDraft, type PipelineGraphDraft } from '@/features/pipelines';
import type { Tag } from '@/entities/tag';
import { t } from '@/shared/i18n';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { type ChatConfigParticipant, useChatEntityAccess, useChatEntityStored } from './useChatEntityStored';
import { EMPTY_DRAFT, TAG_PLACEHOLDER_ID, applyFieldChange, seedDraft, toVersionBody, type ChatPipelineDraft } from './chatPipelineDraft';

/**
 * The entity is read, validated and saved in its OWN project (`participant.entity_meta.project_id`, issue 3962), never
 * the selected one: ids are per project, so a public or other-project agent carrying the selected project's id would
 * be a different agent (see `useChatEntityStored`: where each kind of entity is read, and why Save may be absent).
 */
export interface UseChatPipelineConfigParams {
  /** The chat's project: the project of a participant row that names none (older writers stored none; the server reads such a row in the conversation's project). */
  readonly conversationProjectId?: string | undefined;
  readonly participant: ChatConfigParticipant | null | undefined;
  /** Edit mode only — create mode has its own form and its own POST. */
  readonly enabled: boolean;
  /**
   * Which entity the form edits. `'pipeline'` (the default) hides the
   * instructions field and sends only `step_limit` in `meta`; `'application'`
   * (an agent opened from the participant rail, #1972) shows instructions and
   * merges the stored `meta` before overriding `step_limit`, because the
   * version PUT REPLACES `meta` wholesale and an agent's meta carries more
   * than the step limit (notes, memory block, icon).
   */
  readonly entityType?: 'application' | 'pipeline';
}

export interface UseChatPipelineConfigResult {
  /** Passed straight to `PipelineEditorDeps.renderConfigurationPanels`. */
  readonly renderConfigurationPanels: () => { readonly tools: ReactNode };
  /** Passed straight to `PipelineEditorDeps.onSaveVersion`. */
  readonly onSaveVersion: ((onSuccess: (saved: unknown) => void) => void) | undefined;
  readonly isSavingVersion: boolean;
  /** Why the last Save stored nothing (a pipeline YAML edit it could not write, issue 2928); shown as a toast. */
  readonly saveError: string | undefined;
  readonly clearSaveError: () => void;
  /**
   * `true` once `draft` has actually changed from the last-seeded server
   * snapshot. Passed straight to `PipelineEditorProps.isConfigurationDirty`.
   *
   * `PipelineEditor.tsx`'s own `isDirty` state only ever tracks the Flow tab
   * (node graph) and `isYamlDirty` only the YAML tab
   * (`PipelineEditorParts.tsx`'s `SaveButtonSlotProps.isDirty` doc comment) —
   * neither is ever set by anything this Configuration tab renders. Since
   * `elitea_issues #2223/#2664`'s fix gated Save on `!onSaveVersion ||
   * !isDirty`, an edit made through THIS hook's own fields (welcome message,
   * tags, variables, …) left the button permanently DISABLED — `isDirty`
   * stays `false` forever, the same button that used to be permanently
   * ENABLED before that fix, just failing the opposite way.
   */
  readonly isConfigurationDirty: boolean;
}

/**
 * What a pipeline save stores as `instructions` (issue 2928).
 *
 * A pipeline's `instructions` IS its YAML, and the person edits that in the
 * Flow/YAML editor beside this form, not in `draft`. Saving `draft`'s copy
 * stored the version as loaded, reported success, and left the YAML edit
 * unsaved with Save and Discard both greyed out.
 *
 * - No YAML edit (the live YAML is the one the editor loaded): `draft`, which
 *   holds the stored text. A stored graph the runtime refuses does not hold
 *   back a name or model change.
 * - A YAML edit on the stored version: the live YAML, or `refused` when the
 *   runtime would not run it (the editor disables Save for the same verdict).
 * - A YAML edit made on a different text than the stored one (another
 *   version, or a save not yet read back): `stale`. It is never written over
 *   the stored version, and never dropped silently: the person is told.
 */
type PipelineInstructions =
  | { readonly kind: 'draft' }
  | { readonly kind: 'live'; readonly instructions: string }
  | { readonly kind: 'refused' | 'stale' };

function pipelineInstructions(graph: PipelineGraphDraft | undefined, storedInstructions: string | undefined): PipelineInstructions {
  const stored = storedInstructions ?? '';
  if (graph === undefined || graph.instructions === graph.baseInstructions || graph.instructions === stored) return { kind: 'draft' };
  if (graph.baseInstructions !== stored) return { kind: 'stale' };
  return graph.admission.isAdmissible ? { kind: 'live', instructions: graph.instructions } : { kind: 'refused' };
}

function unsavedYamlMessage(kind: 'refused' | 'stale'): string {
  return kind === 'stale'
    ? t('processes.chat.pipelineConfig.yamlStale', 'The YAML was not saved: this pipeline changed since the editor loaded it. Copy your YAML, reopen the pipeline, then paste and save again.')
    : t('processes.chat.pipelineConfig.yamlRefused', 'The YAML was not saved: the runtime would not run it. The nodes and the YAML editor say what to fix.');
}

type ConfigNotice = { readonly variant: 'error' | 'info'; readonly message: string };

/** What the form says above (or instead of) its fields: a failed read, or why nothing can be saved. */
function configNotice(loadError: unknown, readOnlyReason: 'public' | 'noRight' | undefined): ConfigNotice | undefined {
  if (loadError !== undefined && loadError !== null) {
    return { variant: 'error', message: t('processes.chat.entityConfig.loadError', 'The configuration could not be loaded. Close the editor and open it again.') };
  }
  if (readOnlyReason === 'public') {
    return { variant: 'info', message: t('processes.chat.entityConfig.publicReadOnly', 'This is a published catalogue entry. It is read-only here, so Save is not available.') };
  }
  if (readOnlyReason === 'noRight') {
    return { variant: 'info', message: t('processes.chat.entityConfig.noRight', 'You may not change agents and pipelines in this project, so Save is not available.') };
  }
  return undefined;
}

/** A failed read shows its error INSTEAD of the form: an empty form would read as "nothing configured". */
function withNotice(notice: ConfigNotice | undefined, form: ReactNode): ReactNode {
  if (notice === undefined) return form;
  const banner = <BannerMessage message={notice.message} variant={notice.variant} />;
  return notice.variant === 'error' ? banner : <>{banner}{form}</>;
}

/** A participant's id of an object, or nothing when it is not a GUID. */
const guidOrNone = (value: unknown): string | undefined => parseObjectId(value) ?? undefined;

export function useChatPipelineConfig({
  participant,
  conversationProjectId,
  enabled,
  entityType = 'pipeline',
}: UseChatPipelineConfigParams): UseChatPipelineConfigResult {
  const access = useChatEntityAccess(participant, conversationProjectId);
  const { projectId } = access;
  const applicationId = guidOrNone(participant?.entity_meta?.id);
  const versionId = guidOrNone(participant?.entity_settings?.version_id);
  const { active, version, application, loadError, refetch } = useChatEntityStored({ access, applicationId, versionId, enabled });

  const [draft, setDraft] = useState<ChatPipelineDraft>(EMPTY_DRAFT);
  // Set by every field/tag edit below, cleared by the re-seed effect right
  // under it — the same "own state, reset on identity/version change" shape
  // `PipelineEditor.tsx`'s `isDirty`/`onIdentityReset` already uses for the
  // Flow tab. A successful save runs through the SAME path: `onSaveVersion`'s
  // `refetch()` changes `version`, which re-fires the seed effect below.
  const [isConfigurationDirty, setIsConfigurationDirty] = useState(false);
  const draftRef = useRef(draft);
  useEffect(() => {
    draftRef.current = draft;
  }, [draft]);

  /*
   * Re-seeded whenever the SERVER's version changes — which includes the
   * refetch after a save, so re-opening the editor shows what was stored
   * rather than what was typed (ELITEA-0928 step 7). Keyed on the two ids as
   * well, so switching participants inside one open editor cannot leave the
   * previous pipeline's text in the fields.
   */
  useEffect(() => {
    if (!active || version === undefined) return;
    setDraft(seedDraft(version, versionId, application));
    setIsConfigurationDirty(false);
  }, [active, version, application, versionId]);

  const onFieldChange = useCallback((path: string, value: unknown) => {
    setDraft((previous) => applyFieldChange(previous, path, value));
    setIsConfigurationDirty(true);
  }, []);

  const onTagsChange = useCallback((next: readonly Tag[]) => {
    const names = next.map((tag) => tag.name).filter((name) => name.trim() !== '');
    setDraft((previous) => ({ ...previous, version_details: { ...previous.version_details, tags: names } }));
    setIsConfigurationDirty(true);
  }, []);

  const tagValue = useMemo<readonly Tag[]>(
    () => (draft.version_details.tags ?? []).map((name) => ({ id: TAG_PLACEHOLDER_ID, name, data: undefined })),
    [draft.version_details.tags],
  );

  const { onSave, isSaving } = applicationWriteHooks.useSaveVersion();
  const queryClient = useQueryClient();

  const notice = configNotice(loadError, access.readOnlyReason);
  const renderConfigurationPanels = useCallback(
    () => ({
      // The layout's one REQUIRED slot. `null` on purpose — see this module's
      // own doc comment for why the Tools panel is not offered here.
      tools: null,
      information: withNotice(
        notice,
        <CreateAgentForm
          entityType={entityType}
          showInstructions={entityType === 'application'}
          // A saved agent opened from the chat opens its Instructions in Preview (issue 3577).
          instructions={{ initialViewMode: 'preview' }}
          values={draft}
          onFieldChange={onFieldChange}
          generalSlots={{
            tags: (
              <AgentTagEditor
                projectId={projectId}
                value={tagValue}
                onChange={onTagsChange}
              />
            ),
          }}
        />,
      ),
    }),
    [draft, onFieldChange, projectId, tagValue, onTagsChange, entityType, notice],
  );

  // What the save carries over from the stored version: its name, and for an
  // agent its stored `meta` (the version PUT replaces `meta` wholesale).
  const storedVersion = useMemo(
    () => ({
      name: version?.name,
      instructions: version?.instructions,
      meta: entityType === 'application' ? (version?.meta as Record<string, unknown> | undefined) : undefined,
    }),
    [version?.name, version?.instructions, version?.meta, entityType],
  );

  const readGraphDraft = usePipelineGraphDraft();
  // The version body to save, with a pipeline's live YAML (issue 2928);
  // undefined while that YAML is refused, so nothing is sent.
  const [saveError, setSaveError] = useState<string>();
  const clearSaveError = useCallback(() => setSaveError(undefined), []);
  const versionBody = useCallback((): ReturnType<typeof toVersionBody> | undefined => {
    const instructions: PipelineInstructions = entityType === 'pipeline' ? pipelineInstructions(readGraphDraft(), storedVersion.instructions) : { kind: 'draft' };
    if (instructions.kind === 'refused' || instructions.kind === 'stale') {
      setSaveError(unsavedYamlMessage(instructions.kind));
      return undefined;
    }
    setSaveError(undefined);
    const body = toVersionBody(draft, storedVersion.name, storedVersion.meta);
    return instructions.kind === 'live' ? { ...body, instructions: instructions.instructions } : body;
  }, [entityType, readGraphDraft, storedVersion, draft]);

  const onSaveVersion = useCallback(
    (onSuccess: (saved: unknown) => void) => {
      if (projectId === undefined || applicationId === undefined || versionId === undefined) return;
      const body = versionBody();
      if (body === undefined) return;
      void onSave({
        projectId,
        applicationId,
        versionId,
        version: body,
        applicationName: draft.name,
        applicationDescription: draft.description,
      }).then((result) => {
        // Only a real save reports success. `useSaveVersion` resolves with
        // `undefined` on failure (it keeps the error in its own state), and
        // reporting that as saved would clear the editor's dirty flag over an
        // edit the server never took.
        if (result !== undefined) {
          // Saved: nothing is unsaved until the next edit. An edit made while
          // the save was in flight stays dirty (the draft is no longer the
          // body that was sent), and is kept rather than re-seeded over.
          if (draftRef.current === draft) {
            setIsConfigurationDirty(false);
            refetch();
          }
          // The conversation's participant rows carry the entity's name; a
          // rename made here must reach the rail and the transcript (#2096).
          void queryClient.invalidateQueries({ queryKey: ['conversation', 'details'] });
          onSuccess(result);
        }
      });
    },
    [projectId, applicationId, versionId, onSave, draft, versionBody, refetch, queryClient],
  );

  return {
    renderConfigurationPanels,
    onSaveVersion: active && access.mayWrite ? onSaveVersion : undefined,
    isSavingVersion: isSaving,
    isConfigurationDirty,
    saveError,
    clearSaveError,
  };
}
