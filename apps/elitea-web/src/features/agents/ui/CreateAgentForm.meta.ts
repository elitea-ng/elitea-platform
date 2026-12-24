/**
 * `CreateAgentForm`'s version meta controls (issue 1895) and its Instructions
 * extras (issue 3423), split out for the §3.5 file-length budget: whether the
 * Advanced panel shows the meta controls and the server's refusal of each on
 * the last save, and what the Instructions field's mention lists read.
 */
import type { ReactNode } from 'react';
import { useMemo } from 'react';

import type { VersionToolRef } from '@/shared/api/generated/model';

import type { MentionableTool } from '../lib/hooks/instructionsMention.helpers';
import { toMentionableTools } from '../lib/versionTools';
import type { AgentDraftValues } from '../model/types';
import type { useCreateAgentFormState } from '../model/useCreateAgentFormState';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

/** The version meta controls a page that saves the meta shows (issue 1895). */
export interface CreateAgentMetaControls {
  /** 422 `context_block_invalid` on the last save (`contextBlockRefusal`), for the Conversation history field. */
  readonly contextHistoryError?: string | undefined;
}

/** The Advanced panel's meta controls: shown only when the page gave `metaControls`. */
export function advanceMetaProps(
  state: ReturnType<typeof useCreateAgentFormState>,
  metaControls: CreateAgentMetaControls | undefined,
  entityType: 'application' | 'pipeline',
) {
  return {
    showOutputContract: metaControls !== undefined,
    contentControls: {
      citations: { value: state.citations, onChange: state.onCitationsChange },
      contextHistory: { value: state.contextHistory, onChange: state.onContextHistoryChange, error: metaControls?.contextHistoryError },
      // A pipeline never gets the skill catalogue (ADR-0050 amendment 3): no switch for it.
      ...(entityType === 'application' ? { projectSkills: { value: state.useProjectSkills, onChange: state.onUseProjectSkillsChange } } : {}),
    },
  };
}

/**
 * What the Instructions field needs beyond the form values, grouped into one prop for the §3.5
 * 12-prop budget.
 */
export interface CreateAgentFormInstructions {
  /**
   * The "Edit with AI" trigger (`features/agents`' `EditInstructionsWithAiButton`). Rendered
   * beside the Instructions block, and omitted entirely when the caller has nothing to mount —
   * the button gates itself on top of that (see its own doc comment), so a caller passing it
   * never has to know whether the backend serves the feature.
   */
  readonly aiEditSlot?: ReactNode | undefined;
  /** The agent's project: the "~" skill list reads the version's skills from it. */
  readonly projectId?: string | undefined;
  /** The version being edited: the "~" skill list is that version's, and the "/" list's validation key names it. */
  readonly versionId?: VersionId | string | undefined;
  /**
   * The version's attached toolkits, MCPs, agents and pipelines as the server sends them. Typing
   * "/" lists them (issue 3423); without them the list has nothing to offer.
   */
  readonly tools?: readonly VersionToolRef[] | undefined;
  /**
   * The mode Instructions opens in (issue 3577, v1): a saved agent passes
   * `preview`. Absent, an agent's Instructions opens in `edit`; a pipeline's
   * YAML has no Preview / Edit switch at all.
   */
  readonly initialViewMode?: 'edit' | 'preview' | undefined;
}

/** The Instructions field's mention inputs, as `InstructionsInput` takes them. */
interface InstructionsMentionProps {
  readonly applicationId: AgentId | undefined;
  readonly entityProjectId: string | undefined;
  readonly versionId: VersionId | string | undefined;
  readonly tools: readonly MentionableTool[];
}

/**
 * The Instructions field's extras: the AI edit trigger, and what its "/" and "~" lists read
 * (issue 3423). The version id falls back to the form's own `version_details.id`.
 */
export function useInstructionsExtras(
  instructions: CreateAgentFormInstructions | undefined,
  values: AgentDraftValues,
  entityType: 'application' | 'pipeline',
): {
  readonly aiEditSlot: ReactNode;
  readonly mention: InstructionsMentionProps;
  readonly initialViewMode: 'edit' | 'preview' | undefined;
} {
  const tools = instructions?.tools;
  const mentionTools = useMemo(() => toMentionableTools(tools), [tools]);
  return {
    aiEditSlot: instructions?.aiEditSlot,
    initialViewMode: entityType === 'pipeline' ? undefined : (instructions?.initialViewMode ?? 'edit'),
    mention: {
      applicationId: values.id,
      entityProjectId: instructions?.projectId,
      versionId: instructions?.versionId ?? values.version_details?.id,
      tools: mentionTools,
    },
  };
}
