import type { ReactNode } from 'react';
import { useState } from 'react';

import type { SxProps, Theme } from '@mui/material/styles';

import { hasBackendCapability } from '@/shared/config/backendCapabilities';
import { t } from '@/shared/i18n';
import { useApplicationPermissionState } from '@/shared/lib/applicationEditAccess';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { AiSparkleIcon } from '@/shared/ui/icons/ai-sparkle-icon';

import { PipelineDraftDialog } from './PipelineDraftDialog';

/**
 * "Build with AI" on a new pipeline and "Edit with AI" on a saved one.
 *
 * Shown only when this build serves the draft routes (`aiGeneration`) and the
 * person may make the change: Build needs the permission to create a pipeline,
 * Edit the page's own answer that the pipeline is editable by them. A version
 * that is published (or embedded) is a release and is read-only, so it shows
 * no Edit with AI. The routes check the same things again.
 */
export type PipelineAiDraftButtonProps =
  | { readonly mode: 'build'; readonly projectId: string | undefined }
  | {
      readonly mode: 'edit';
      readonly projectId: string | undefined;
      /** The page says the pipeline is editable by this person (not a public view, not read-only). */
      readonly canEdit: boolean;
      readonly applicationId: string | undefined;
      readonly version: { readonly id: string; readonly status: string; readonly instructions?: string | undefined } | undefined;
    };

const NOT_EDITABLE: ReadonlySet<string> = new Set(['published', 'embedded']);

function useMayDraft(props: PipelineAiDraftButtonProps): boolean {
  const mayCreate = useApplicationPermissionState(props.projectId, PERMISSIONS.pipelines.create).allowed;
  if (!hasBackendCapability('aiGeneration')) return false;
  if (props.mode === 'build') return mayCreate;
  const { canEdit, applicationId, version } = props;
  return canEdit && applicationId !== undefined && version !== undefined && !NOT_EDITABLE.has(version.status);
}

export function PipelineAiDraftButton(props: PipelineAiDraftButtonProps): ReactNode {
  // The dialog is open for ONE pipeline and version: a different one closes it (and its request with it), and it stays closed if the first comes back.
  const [openFor, setOpenFor] = useState<string | undefined>(undefined);
  const may = useMayDraft(props);
  const edit =
    props.mode === 'edit' && props.applicationId !== undefined && props.version !== undefined
      ? { applicationId: props.applicationId, versionId: props.version.id, savedInstructions: props.version.instructions ?? '' }
      : undefined;
  const target = edit === undefined ? 'build' : `${edit.applicationId}|${edit.versionId}`;
  if (openFor !== undefined && openFor !== target) setOpenFor(undefined);
  if (!may) return null;
  const open = openFor === target;
  return (
    <>
      <BaseBtn variant="secondary" size="small" startIcon={<AiSparkleIcon />} data-testid={`pipeline-${props.mode}-with-ai-button`} onClick={() => setOpenFor(target)} sx={buttonSx}>
        {props.mode === 'build' ? t('features.agents.generateAgentButton.label', 'Build with AI') : t('features.agents.aiEdit.button', 'Edit with AI')}
      </BaseBtn>
      {open && (
        <PipelineDraftDialog open onClose={() => setOpenFor(undefined)} projectId={props.projectId} mode={props.mode} edit={edit} />
      )}
    </>
  );
}

const buttonSx: SxProps<Theme> = (theme: Theme) => ({
  borderRadius: theme.vars.shape.radiusPill,
  color: theme.vars.palette.role.primaryText,
});
