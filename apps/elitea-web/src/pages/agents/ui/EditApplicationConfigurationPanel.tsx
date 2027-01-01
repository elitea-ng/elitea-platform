/**
 * The agent editor's Configuration panel — the form and the tools list.
 *
 * Lifted verbatim out of `EditApplication.tsx` when the Evaluation tab landed
 * beside it: the page now composes two panels rather than one, and the
 * §3.5 400-line budget leaves no room to hold both inline. Nothing about the
 * panel changed in the move; every comment below is the one the page carried.
 */
import type { ReactNode } from 'react';
import { useCallback } from 'react';

import Box from '@mui/material/Box';

import { newTag, type Tag } from '@/entities/tag';
import {
  AgentIconEditor,
  AgentTagEditor,
  ApplicationEditorNotes,
  ApplicationInformation,
  ApplicationMcpAccessToggle,
  contextBlockRefusal,
  CreateAgentForm,
} from '@/features/agents';
import { AgentSkillsPanel } from '@/features/agent-skills';
import { VersionDiscoverySwitch } from '@/features/item-discovery-switch';
import type { AgentLlmSettings } from '@/shared/api/agentLlmSettings';
import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
import { AgentModelSettings } from '@/widgets/agent-model-settings';

import { runCapRefusal } from '../lib/agentSaveErrorMessage';
import type { EditApplicationEditorBridge } from '../lib/useEditApplicationEditorBridge';
import type { EditApplicationVersionFieldsState } from '../lib/useEditApplicationVersionFields';
import { useSkillNav } from '../lib/useSkillNav';
import { EditApplicationToolsPanel } from './EditApplicationToolsPanel';
import { EditApplicationTriggersPanel } from './EditApplicationTriggersPanel';
import { MetaSectionSlot } from './meta/MetaSectionSlot';
import { RunCapsSection } from './meta/RunCapsSection';
import { parseObjectId, type AgentId } from '@elitea/client-core/ids';

const mcpTagName = 'mcp';

function withMcpExposure(tags: readonly Tag[], enabled: boolean): readonly Tag[] {
  const withoutMcp = tags.filter((tag) => tag.name !== mcpTagName);
  if (!enabled) return withoutMcp;
  const existing = tags.find((tag) => tag.name === mcpTagName);
  return [...withoutMcp, existing ?? newTag(mcpTagName)];
}

export interface EditApplicationConfigurationPanelProps {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  readonly activeVersion: ApplicationVersionDetail | undefined;
  readonly editor: EditApplicationEditorBridge;
  readonly versionFields: EditApplicationVersionFieldsState;
  readonly isEditorDisabled: boolean;
  /** An installed agent (ADR-0051): the definition shows but cannot change; name, description, icon, tags stay editable. */
  readonly definitionLocked?: boolean;
  readonly isDirty: boolean;
  readonly isReadOnly: boolean;
  readonly onModelSettingsChange: (next: AgentLlmSettings) => void;
  /**
   * The AI-assisted instructions edit. Passed IN rather than built here: that
   * affordance gates itself on backend capability, and this panel has no
   * business knowing the rule.
   */
  readonly instructionsAiEditSlot?: ReactNode | undefined;
  /** The last save's failure; a refusal of `meta.context` shows on the Conversation history field. */
  readonly saveError?: unknown;
}

/**
 * The `meta` keys the Information panel's "Forked from" row reads, narrowed to
 * the string ids it needs.
 *
 * Deliberately a local twin of `pages/pipelines/ui/
 * EditPipelineConfigurationPanel.tsx`'s function of the same name rather than a
 * shared export: `features/agents`' curated public API is full (20/20 under the
 * §3.3 budget), and the two page slices may not import one another. The body is
 * five lines of `typeof` narrowing over an opaque jsonb map — the same
 * "deliberate duplication" `entities/application/model/types.ts` documents for
 * the version shapes themselves.
 */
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
  const forkedProjectId =
    parseObjectId(parentProjectId) ?? undefined;
  const forkedApplicationId =
    parseObjectId(parentEntityId) ?? undefined;
  const listingId = parseObjectId(meta['origin_listing_id']) ?? undefined;
  const listingName = meta['origin_listing_name'];
  return {
    isForked: forkedProjectId !== undefined && forkedApplicationId !== undefined,
    forkedProjectId,
    forkedApplicationId,
    forkedListing: listingId === undefined ? undefined : { id: listingId, name: typeof listingName === 'string' ? listingName : '' },
  };
}

/**
 * `elitea_issues: #6627` — `application_versions.meta.icon_meta`, narrowed to
 * the `{name?, url}` shape `AgentIconEditor` binds. A local twin of
 * `forkOrigin` above for the same reason (this panel's own `meta` read, not a
 * shared export — `features/agents`' curated barrel has no room, see that
 * barrel's own `AgentIconEditor` doc comment).
 */
function applicationIconMetaOf(
  activeVersion: ApplicationVersionDetail | undefined,
): { readonly name?: string | undefined; readonly url: string } | null {
  const meta: Record<string, unknown> = activeVersion?.meta ?? {};
  const iconMeta = meta['icon_meta'];
  if (iconMeta === null || typeof iconMeta !== 'object') return null;
  const url = (iconMeta as Record<string, unknown>)['url'];
  if (typeof url !== 'string' || url === '') return null;
  const name = (iconMeta as Record<string, unknown>)['name'];
  return { url, ...(typeof name === 'string' ? { name } : {}) };
}

/**
 * The Instructions field's extras (issue 3423): the AI edit slot, and the version, tools and project its mention lists read.
 * A saved agent's Instructions opens in Preview (issue 3577, v1).
 */
function instructionsOf(props: EditApplicationConfigurationPanelProps) {
  return {
    initialViewMode: 'preview' as const,
    aiEditSlot: props.instructionsAiEditSlot,
    projectId: props.projectId,
    versionId: props.activeVersion?.id,
    tools: props.activeVersion?.tools,
  };
}

export function EditApplicationConfigurationPanel(props: EditApplicationConfigurationPanelProps): ReactNode {
  const {
    projectId,
    applicationId,
    activeVersion,
    editor,
    versionFields,
    isEditorDisabled,
    isDirty,
    isReadOnly,
    onModelSettingsChange,
  } = props;
  const locked = props.definitionLocked === true;
  const definitionDisabled = isEditorDisabled || locked;
  const skillNav = useSkillNav(applicationId);
  const tags = versionFields.fields.tags;
  const setTags = versionFields.setTags;
  const handleMcpAccessChange = useCallback(
    (enabled: boolean) => setTags(withMcpExposure(tags, enabled)),
    [setTags, tags],
  );
  const mcpAccessEnabled = tags.some((tag) => tag.name === mcpTagName);
  const fork = forkOrigin(activeVersion);
  const iconMeta = applicationIconMetaOf(activeVersion);
  const onNotesChange = useCallback(
    (value: string) => {
      versionFields.applyFieldChange('version_details.notes', value);
    },
    [versionFields],
  );

  return (
    <Box data-testid="edit-application-configuration-tab-panel">
      <CreateAgentForm
        values={editor.values}
        onFieldChange={editor.onFieldChange}
        disabled={isEditorDisabled}
        definitionDisabled={definitionDisabled}
        metaControls={{ contextHistoryError: contextBlockRefusal(props.saveError) }}
        /* #345 — the tag control. It reaches the wire through
           `toVersionSaveBody`'s `tags`, which `UpdateVersion` now
           writes as association rows. */
        /* Issue 3423: "/" lists the version's attached tools and "~" its
           skills, so the field needs the version, its tools and the project. */
        instructions={instructionsOf(props)}
        generalSlots={{
          icon: (
            <AgentIconEditor
              projectId={projectId}
              applicationId={applicationId}
              versionId={activeVersion?.id}
              agentName={editor.values.name ?? ''}
              iconMeta={iconMeta}
              disabled={isEditorDisabled}
            />
          ),
          tags: (
            <>
              <VersionDiscoverySwitch
                projectId={projectId}
                applicationId={applicationId}
                version={activeVersion}
                disabled={isEditorDisabled}
              />
              <ApplicationMcpAccessToggle
                checked={mcpAccessEnabled}
                onChange={handleMcpAccessChange}
                disabled={isEditorDisabled}
                entityType="agent"
              />
              <AgentTagEditor projectId={projectId} value={tags} onChange={setTags} />
            </>
          ),
        }}
        modelSettingsSlot={
          <AgentModelSettings
            projectId={projectId}
            value={editor.values.version_details.llm_settings}
            onChange={onModelSettingsChange}
            disabled={definitionDisabled}
          />
        }
      />
      {/*
       * #307 — tool attach/detach, the last of the "correctly-wired
       * components with no mount point". See
       * `./EditApplicationToolsPanel.tsx` for what this page owns
       * and `features/agents`' `AgentToolsPanel` for the composition
       * itself. Both writes hit the server immediately (the
       * `entity_tool_mapping` relation endpoint), independently of
       * this page's Save button.
       */}
      <EditApplicationToolsPanel
        projectId={projectId}
        applicationId={applicationId}
        activeVersion={activeVersion}
        versionFields={versionFields}
        isDirty={isDirty}
        isReadOnly={isReadOnly || locked}
      />
      {/*
       * The SKILLS section (gap 11). Skills could be created, versioned,
       * published and exported in this app and attached to NOTHING — the
       * agent editor had no section for them, so the whole feature was
       * write-only. `entity_skill_mapping` is keyed by the VERSION id, which
       * is why the panel takes `activeVersion.id` and not the agent id, and
       * why it says so rather than rendering a picker when there is no saved
       * version yet.
       *
       * Placed after the tools panel, which is where production puts it
       * (SKILLS follows TOOLS/MODULES and precedes CHAT STARTERS).
       */}
      <AgentSkillsPanel
        projectId={projectId}
        appVersionId={activeVersion?.id}
        disabled={isReadOnly || locked}
        onCreateNew={skillNav.createNew}
        onOpenSkill={skillNav.openInNewTab}
        returnedSkillId={skillNav.returnedSkillId}
        onReturnedSkillHandled={skillNav.clearReturnedSkill}
      />
      {/*
       * Legacy issue 6656 — the agent's inbound webhook. It replaces the
       * "Webhook secret" model setting, which wrote a value no server code
       * read. The trigger is the pipeline's own, keyed by the version id.
       */}
      <EditApplicationTriggersPanel
        projectId={projectId}
        versionId={activeVersion === undefined ? undefined : activeVersion.id}
        isReadOnly={isReadOnly}
      />
      {/* Issue 3137 — `meta.run_caps`, bounded by the agent's tier cap. */}
      {!isReadOnly && (
        <MetaSectionSlot>
          <RunCapsSection
            versionFields={versionFields}
            disabled={definitionDisabled}
            projectId={projectId}
            applicationId={applicationId}
            refusal={runCapRefusal(props.saveError)}
          />
        </MetaSectionSlot>
      )}
      {/*
       * #898 — the EDITOR NOTES accordion. Free-text documentation for the
       * author: never sent to the model, to chat or to execution, and stored
       * in `meta.notes` (there is no column, by design — see the barrel's own
       * export comment). Placed between SKILLS and INFORMATION because that is
       * where the baseline puts it: `frontends/EliteaUI/.../
       * ApplicationConfigurationForm.jsx:68` renders `<ApplicationEditorNotes/>`
       * as the last child before `<ApplicationInformation/>`.
       */}
      <ApplicationEditorNotes
        notes={versionFields.fields.notes}
        onNotesChange={onNotesChange}
        disabled={isEditorDisabled}
      />
      {/*
       * #846 — the Information accordion (agent id, version id, "Forked
       * from"). It was ported, unit-tested and exported, and its ONLY caller
       * was the PIPELINE editor: the agent editor — the screen the baseline
       * writes it for — never mounted it, so 17 legacy UI tests timed out on
       * `agent-information-section` and a person editing an agent had no way
       * to read the ids an external caller needs.
       *
       * Last, after SKILLS, because that is where the baseline puts it:
       * `frontends/EliteaUI/.../ApplicationConfigurationForm.jsx:72` renders
       * `<ApplicationInformation/>` as the final child of the configuration
       * column, below every other section.
       *
       * `isPipeline={false}` — the trigger/schedule rows and the "Show
       * pipeline" link stay off and the panel issues no trigger request. An
       * agent's trigger (legacy issue 6656) has its own Triggers section above. Everything else is the same data the
       * pipeline panel passes: the page's own `applicationId`, the open
       * version's `id`, and the fork origin read off `version_details.meta`.
       */}
      <ApplicationInformation
        id={applicationId === undefined ? undefined : String(applicationId)}
        versionId={activeVersion?.id}
        isPipeline={false}
        isForked={fork.isForked}
        forkedProjectId={fork.forkedProjectId}
        forkedApplicationId={fork.forkedApplicationId}
        forkedListing={fork.forkedListing}
      />
    </Box>
  );
}
