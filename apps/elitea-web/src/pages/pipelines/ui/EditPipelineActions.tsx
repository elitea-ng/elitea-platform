import type { ComponentProps, ReactNode } from 'react';
import { useCallback, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { useNavigate } from '@tanstack/react-router';

import type { ApplicationDetail, ApplicationVersionDetail } from '@/shared/api/generated/model';
import { applicationServerErrorMessage } from '@/features/agents';
import { t } from '@/shared/i18n';
import { useApplicationPermissionState } from '@/shared/lib/applicationEditAccess';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';
import { PipelineAiDraftButton } from '@/widgets/pipeline-ai-draft';

import { EntityLifecycleControls } from '@/features/agent-lifecycle';

import { useEditPipelineAccess } from '../lib/useEditPipelineAccess';
import { useForkTargetProjects } from '../lib/useForkTargetProjects';
import { usePipelineEntityActions } from '../lib/usePipelineEntityActions';
import { ChatWithPipelineButton } from './ChatWithPipelineButton';

/**
 * The pipeline editor's entity-level actions, mounted next to the save bar —
 * the pipelines twin of `pages/agents/ui/EditApplicationActions.tsx`. Split
 * into its own file rather than inlined into `EditPipeline.tsx` for the same
 * reason the agents page did it: the error state and its `?.` unwrapping would
 * push that page over its §3.5 complexity/line budgets.
 *
 * EXPORT AND DELETE ARE REAL NOW. This file used to state that both "have no
 * pipeline-side mount point yet", and the legacy suite's
 * `test_delete_pipeline_via_ui_menu` and `test_export_pipeline_if_available`
 * had nothing to drive. Both are items of the `⋮` menu, which is where the
 * reference puts them (Share, Fork, Export, Delete) — the agent editor keeps
 * its own toolbar buttons instead, so neither control is offered twice. The
 * work itself is `../lib/usePipelineEntityActions.ts`; delete is confirmed by
 * typing the pipeline's name, the same gate the agent editor uses.
 *
 * Not rendered on the public project (`EditPipeline`'s
 * `showPipelineActions`): the participant's `entity_meta.project_id` must
 * equal the conversation's project, so a public viewer's chat would attach
 * cleanly and then refuse every message (see `ChatWithPipelineButton`). A
 * Viewer of a team project chats in their own project, so it works, and they
 * get this row (issue 3509). Every write here gates itself on its own
 * permission (Delete on `application.delete`, the menu's items in
 * `EntityLifecycleControls`); a new write added here needs its own gate too.
 */
export interface EditPipelineActionsProps {
  /** The pipeline's id, as the route carries it. `undefined` while the route param is unparseable — the action then renders disabled rather than acting on a wrong id. */
  readonly applicationId: string | undefined;
  readonly detail: ApplicationDetail | undefined;
  /** Currently-open version — the Chat button pins the conversation's participant to it. */
  readonly activeVersion: ApplicationVersionDetail | undefined;
  /** The selected project — the Chat button creates its conversation there. */
  readonly projectId: string | undefined;
  /** The list tab the editor was opened from; the share link points back at it. */
  readonly tab: string | undefined;
}

/** The open version's Editor notes; a function of its own to keep the component under its complexity budget. */
function notesOf(version: ApplicationVersionDetail | undefined): string | undefined {
  return version?.notes;
}

/** Edit with AI is offered once the permission list has answered and the pipeline is not read-only for this person. */
function mayEdit(access: { readonly settled: boolean; readonly isReadOnly: boolean }): boolean {
  return access.settled && !access.isReadOnly;
}

type MenuActions = NonNullable<ComponentProps<typeof EntityLifecycleControls>['entityActions']>;

interface MenuActionsInput {
  readonly onExport: () => void;
  readonly onDelete: () => void;
  readonly onRunHistory: () => void;
  readonly canDelete: boolean;
  readonly canOpenHistory: boolean;
}

/** The ENTITY items of the `⋮` menu: Delete needs `application.delete`, Run history an id the route can parse. */
function menuActions({ onExport, onDelete, onRunHistory, canDelete, canOpenHistory }: MenuActionsInput): MenuActions {
  return {
    onExport,
    ...(canDelete ? { onDelete } : {}),
    ...(canOpenHistory ? { onRunHistory } : {}),
  };
}

export function EditPipelineActions({ applicationId, detail, activeVersion, projectId, tab }: EditPipelineActionsProps): ReactNode {
  const forkTargets = useForkTargetProjects(projectId);
  const [error, setError] = useState<string | undefined>(undefined);
  const [deleteOpen, setDeleteOpen] = useState(false);
  // Issue 3509: a Viewer keeps Chat and the menu, but Delete only with `application.delete`.
  const canDelete = useApplicationPermissionState(projectId, PERMISSIONS.applications.delete).allowed;

  const handleChatError = useCallback(
    // The server's own refusal when it gave one (an agent or pipeline whose
    // attachments break the composition rule, FU-244), else the generic text.
    (error?: unknown) => setError(applicationServerErrorMessage(error, t('pages.pipelines.editPipeline.chatError', 'Failed to open a chat with this pipeline.'))),
    [],
  );
  const handleExportError = useCallback(
    () => setError(t('pages.pipelines.editPipeline.exportError', 'Failed to export this pipeline.')),
    [],
  );
  const handleDeleteError = useCallback(
    () => setError(t('pages.pipelines.editPipeline.deleteError', 'Failed to delete this pipeline.')),
    [],
  );

  const navigate = useNavigate();
  // A Viewer has no run history, as in the editor itself (`ConfigurationTab`).
  const access = useEditPipelineAccess(projectId);
  // The Run history page (#3894); the menu entry is omitted while the route's id is unparseable.
  const openRunHistory = useCallback(() => {
    if (applicationId === undefined) return;
    // The open version goes along, so closing the page comes back to it.
    void navigate({
      to: '/pipelines/$tab/$agentId/history',
      params: { tab: tab ?? 'latest', agentId: applicationId },
      search: { version: activeVersion?.id },
    });
  }, [navigate, tab, applicationId, activeVersion]);

  const actions = usePipelineEntityActions({
    projectId,
    applicationId,
    name: detail?.name,
    versionId: activeVersion?.id,
    tab,
    onExportError: handleExportError,
    onDeleteError: handleDeleteError,
  });

  return (
    <Box sx={wrapperSx}>
      {error !== undefined && (
        <Typography
          role="alert"
          variant="bodySmall"
        >
          {error}
        </Typography>
      )}
      {/* Edit with AI: only for a person who may edit, and never on a published version (the button decides). */}
      <PipelineAiDraftButton
        mode="edit"
        projectId={projectId}
        canEdit={mayEdit(access)}
        applicationId={applicationId}
        version={activeVersion}
      />
      <ChatWithPipelineButton
        projectId={projectId}
        applicationId={applicationId}
        name={detail?.name}
        activeVersion={activeVersion}
        onError={handleChatError}
      />
      {/*
       * Share and Fork, the two lifecycle affordances a pipeline can actually
       * use. It gets NO publish item: `Publish` refuses `agent_type =
       * 'pipeline'` with 400 `pipeline_not_publishable`
       * (internal/api/v2/eliteacore/handler.go), so the control is omitted
       * rather than offered and refused. `EntityLifecycleControls` makes that
       * choice from its `entity` prop.
       */}
      <EntityLifecycleControls
        entity="pipelines"
        projectId={projectId}
        projects={forkTargets}
        entityId={applicationId}
        entityName={detail?.name ?? ''}
        tab={tab}
        activeVersionId={activeVersion?.id}
        activeVersionStatus={activeVersion?.status}
        activeVersionNotes={notesOf(activeVersion)}
        entityActions={menuActions({
          onExport: () => {
            setError(undefined);
            void actions.exportPipeline();
          },
          onDelete: () => {
            setError(undefined);
            setDeleteOpen(true);
          },
          onRunHistory: openRunHistory,
          canDelete,
          canOpenHistory: applicationId !== undefined && !access.isReadOnly,
        })}
      />
      <DeleteEntityModal
        open={deleteOpen}
        onClose={() => setDeleteOpen(false)}
        onConfirm={() => {
          void actions.deletePipeline().then(() => setDeleteOpen(false));
        }}
        shouldRequestInputName
        confirming={actions.isDeleting}
        data-testid="pipeline-delete-modal"
        copy={{ title: t('pages.pipelines.editPipeline.deleteTitle', 'Delete pipeline') }}
        {...(detail?.name === undefined ? {} : { name: detail.name })}
      />
    </Box>
  );
}

const wrapperSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: '0.5rem' };
