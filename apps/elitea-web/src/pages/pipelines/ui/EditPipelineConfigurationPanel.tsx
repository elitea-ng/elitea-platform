import type { ReactNode } from 'react';
import { useCallback } from 'react';

import Box from '@mui/material/Box';

import { AgentTagEditor, ApplicationEditorNotes, ApplicationInformation, ApplicationMcpAccessToggle, CreateAgentForm } from '@/features/agents';
import type { AgentLlmSettings } from '@/shared/api/agentLlmSettings';
import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
import { VersionDiscoverySwitch } from '@/features/item-discovery-switch';
import { AgentModelSettings } from '@/widgets/agent-model-settings';

import type { EditPipelineEditorBridge } from '../lib/useEditPipelineEditorBridge';
import type { EditPipelineVersionFieldsState } from '../lib/useEditPipelineVersionFields';
import { EditPipelineToolsPanel } from './EditPipelineToolsPanel';
import { EditPipelineTriggersPanel } from './EditPipelineTriggersPanel';
import { newTag } from '@/entities/tag';
import { parseObjectId, type AgentId } from '@elitea/client-core/ids';

/**
 * The pipeline editor's left pane — the real configuration form, replacing
 * the "Configuration form is not available yet" notice that used to stand
 * here (`../lib/pipelineConfigurationTabGaps.tsx`).
 *
 * **The gap notice's stated reason was stale, not merely optimistic.** It
 * said the six `features/agents`-owned panels were "NOT exported from
 * `features/agents/index.ts` (verified: `grep -n "^export"`, no such names)".
 * That grep was run before `CreateAgentForm`, `AgentTagEditor` and
 * `AgentToolsPanel` landed on that curated API for the AGENT editor's own
 * mount; by the time it was read, `pages/agents/ui/
 * EditApplicationConfigurationPanel.tsx` was already composing the identical
 * set. A pipeline IS an application row, so the same panels compose here.
 *
 * Reference parity (`apps/elitea-ui/src/pages/Applications/Components/
 * Applications/PipelineConfigurationForm.jsx`) and the two deliberate
 * differences:
 *  - **General/Tools/MODULES/Welcome message/Chat starters/Advanced** — all
 *    rendered, through `CreateAgentForm` plus `EditPipelineToolsPanel`.
 *  - **`showInstructions={false}`** — the reference does not put an
 *    instructions box on a pipeline either. A pipeline's `instructions`
 *    column IS the flow graph's YAML, authored on the canvas beside this
 *    pane; a second editor for the same column would let the two disagree.
 *  - **`entityType="pipeline"`** — suppresses the "generate with AI"
 *    affordance in the General header, matching the reference's own
 *    `isFromPipeline` suppression.
 *  - **Information** — rendered, read-only. `showPipeline` opens the stored
 *    document; the trigger rows come from the `pipeline_trigger` endpoint
 *    `ApplicationInformation` already queries.
 *  - **Triggers & schedules** — the pipeline's two UNATTENDED entry points
 *    (issues 192 and 193): an inbound signed URL an external system calls,
 *    and a cron the platform fires. Both are new capability rather than
 *    parity: legacy had them, the Go stack had neither, and the three
 *    `/pipeline_trigger/` routes issue 126 deleted were the legacy API
 *    surface. `EditPipelineTriggersPanel` owns them for the same reason
 *    `EditPipelineToolsPanel` owns the tools grid — this file is a
 *    composition root and that one is a stateful feature with its own
 *    queries.
 *  - **Editor notes** — rendered after the form (Advanced), before
 *    Information, as the reference does (issue 3547). The note lives in the
 *    version's `meta.notes` (#898 closed the backend half: `VersionMeta.notes`
 *    and `VersionWriteRequest.notes` in `v2.yaml`, folded by every Go write
 *    path), held in `useEditPipelineVersionFields` and sent by the Save body.
 */
export interface EditPipelineConfigurationPanelProps {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  readonly activeVersion: ApplicationVersionDetail | undefined;
  readonly editor: EditPipelineEditorBridge;
  readonly versionFields: EditPipelineVersionFieldsState;
  readonly isEditorDisabled: boolean;
  readonly isDirty: boolean;
  readonly isReadOnly: boolean;
  readonly onModelSettingsChange: (next: AgentLlmSettings) => void;
}

/** Issue 3547 — a published (or embedded) version's notes are read-only, as its tools are (`AgentToolsPanel`'s `isVersionLocked`). */
function isVersionLocked(activeVersion: ApplicationVersionDetail | undefined): boolean {
  return activeVersion?.status === 'published' || activeVersion?.status === 'embedded';
}

/** The `meta` keys the Information panel's "Forked from" row reads, narrowed to the string ids it needs. */
function forkOrigin(activeVersion: ApplicationVersionDetail | undefined): {
  readonly isForked: boolean;
  readonly forkedProjectId: string | undefined;
  readonly forkedApplicationId: string | undefined;
  /** The Marketplace listing of a fork from the Marketplace (`origin_listing_id`), when the version names one. */
  readonly forkedListing: { readonly id: string; readonly name: string } | undefined;
} {
  const meta: Record<string, unknown> = activeVersion?.meta ?? {};
  const parentProjectId = meta['parent_project_id'];
  const parentEntityId = meta['parent_entity_id'];
  const forkedProjectId = parseObjectId(parentProjectId) ?? undefined;
  const forkedApplicationId = parseObjectId(parentEntityId) ?? undefined;
  const listingId = parseObjectId(meta['origin_listing_id']) ?? undefined;
  const listingName = meta['origin_listing_name'];
  return {
    isForked: forkedProjectId !== undefined && forkedApplicationId !== undefined,
    forkedProjectId,
    forkedApplicationId,
    forkedListing: listingId === undefined ? undefined : { id: listingId, name: typeof listingName === 'string' ? listingName : '' },
  };
}

export function EditPipelineConfigurationPanel(props: EditPipelineConfigurationPanelProps): ReactNode {
  const { projectId, applicationId, activeVersion, editor, versionFields, isEditorDisabled, isDirty, isReadOnly, onModelSettingsChange } = props;
  const fork = forkOrigin(activeVersion);
  const tags = versionFields.fields.tags;
  const setTags = versionFields.setTags;
  const applyVersionField = versionFields.applyFieldChange;
  const handleNotesChange = useCallback((value: string) => {
    applyVersionField('version_details.notes', value);
  }, [applyVersionField]);
  const handleMcpAccessChange = useCallback((enabled: boolean) => {
    const withoutMcp = tags.filter((tag) => tag.name !== 'mcp');
    const mcpTag = tags.find((tag) => tag.name === 'mcp') ?? newTag('mcp');
    setTags(enabled ? [...withoutMcp, mcpTag] : withoutMcp);
  }, [setTags, tags]);

  return (
    <Box data-testid="edit-pipeline-configuration-panel">
      <CreateAgentForm
        entityType="pipeline"
        showInstructions={false}
        values={editor.values}
        onFieldChange={editor.onFieldChange}
        disabled={isEditorDisabled}
        generalSlots={{
          tags: (
            <>
              <VersionDiscoverySwitch
                projectId={projectId}
                applicationId={applicationId}
                version={activeVersion}
                disabled={isEditorDisabled}
              />
              <ApplicationMcpAccessToggle
                checked={tags.some((tag) => tag.name === 'mcp')}
                onChange={handleMcpAccessChange}
                disabled={isEditorDisabled}
                entityType="pipeline"
              />
              <AgentTagEditor projectId={projectId} value={tags} onChange={setTags} />
            </>
          ),
          afterGeneral: (
            <EditPipelineToolsPanel
              projectId={projectId}
              applicationId={applicationId}
              activeVersion={activeVersion}
              versionFields={versionFields}
              isDirty={isDirty}
              isReadOnly={isReadOnly}
            />
          ),
          beforeAdvanced: (
            <EditPipelineTriggersPanel
              projectId={projectId}
              versionId={activeVersion === undefined ? undefined : activeVersion.id}
              isReadOnly={isReadOnly}
              versionInstructions={activeVersion?.instructions}
            />
          ),
        }}
        modelSettingsSlot={
          <AgentModelSettings
            projectId={projectId}
            value={versionFields.fields.llmSettings}
            onChange={onModelSettingsChange}
            disabled={isEditorDisabled}
          />
        }
      />
      <ApplicationEditorNotes
        notes={versionFields.fields.notes}
        onNotesChange={handleNotesChange}
        disabled={isEditorDisabled || isVersionLocked(activeVersion)}
      />
      <ApplicationInformation
        id={applicationId === undefined ? undefined : String(applicationId)}
        versionId={activeVersion?.id}
        isPipeline
        isForked={fork.isForked}
        forkedProjectId={fork.forkedProjectId}
        forkedApplicationId={fork.forkedApplicationId}
        forkedListing={fork.forkedListing}
        pipelineInstructions={activeVersion?.instructions ?? ''}
        showPipeline
      />
    </Box>
  );
}
