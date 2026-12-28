/**
 * Settings › Backup and restore (issue 3920): the backups the server keeps for
 * the selected project, the "Back up" dialog and the restore dialog.
 *
 * The page is the project administrator's. The rows of the list and the
 * buttons follow the three permissions (`project.backup.create`,
 * `project.backup.download`, `project.restore.apply`); the server checks each
 * one again on every call. A person without `project.backup.create` is told
 * so instead of being shown a table the server would refuse.
 */
import { memo, useCallback, useMemo, useState, type ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import {
  BackupDetailsDialog,
  BackupList,
  CreateBackupDialog,
  DeleteBackupDialog,
  RestoreDialog,
  RestoreHistory,
  RestoreResultDialog,
  faultText,
  useBackupActions,
  useBackupOptions,
  useBackupRowActions,
  useBackups,
  useRestoreFlow,
  useRestores,
  type BackupRowActions,
} from '@/features/project-backup';
import { extractUserPage, useUserListQuery } from '@/entities/user';
import type { ProjectBackupOptionsOutput, ProjectBackupOutput, ProjectRestoreOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { EmptyState } from '@/shared/ui/empty-state';
import { ResultToast, type ResultToastValue } from '@/shared/ui/ResultToast';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { adminPortalUrl, useAdminAccess } from '@/widgets/account-menu';
import { usePermissionSet, usePermissionSetSettled } from '@/widgets/sidebar';
import { SettingsPageTemplate } from '@/widgets/page-templates';

function usePeople(projectId: string | undefined, enabled: boolean): ReadonlyMap<string, string> {
  const query = useUserListQuery(projectId ?? '', { limit: 200 }, { query: { skip: !enabled || projectId === undefined } });
  return useMemo(() => new Map(extractUserPage(query.data).rows.map((row) => [row.id, row.name])), [query.data]);
}

function NoRights(): ReactNode {
  return (
    <EmptyState
      title={t('projectBackup.page.noRights.title', 'You cannot back up this project')}
      description={t(
        'projectBackup.page.noRights.body',
        'Backing up and restoring a project is for project administrators. Ask one of them, or choose another project.',
      )}
      data-testid="backup-no-rights"
    />
  );
}

interface HeaderButtonsProps {
  readonly canCreate: boolean;
  readonly canRestore: boolean;
  readonly restoreBusy: boolean;
  readonly onCreate: () => void;
  readonly onRestore: () => void;
}

function HeaderButtons({ canCreate, canRestore, restoreBusy, onCreate, onRestore }: HeaderButtonsProps): ReactNode {
  return (
    <>
      {canRestore ? (
        <BaseBtn variant="secondary" onClick={onRestore} data-testid="backup-restore-button">
          {restoreBusy ? t('projectBackup.page.restoreRunning', 'Restore in progress') : t('projectBackup.page.restore', 'Restore from file')}
        </BaseBtn>
      ) : null}
      {canCreate ? (
        <BaseBtn variant="contained" onClick={onCreate} data-testid="backup-create-button">
          {t('projectBackup.page.create', 'Back up')}
        </BaseBtn>
      ) : null}
    </>
  );
}

function RetentionNotice({ options }: { readonly options: ProjectBackupOptionsOutput | undefined }): ReactNode {
  if (options === undefined) return undefined;
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="backup-retention">
      {t(
        'projectBackup.page.retention',
        'The server keeps at most {{kept}} backups for {{days}} days each. A restore never replaces anything: it only adds objects.',
        { kept: options.limits.max_kept, days: options.limits.keep_days },
      )}
    </Typography>
  );
}

interface BodyProps {
  readonly projectId: string | undefined;
  readonly settled: boolean;
  readonly canCreate: boolean;
  readonly canDownload: boolean;
  readonly canRestore: boolean;
  readonly backups: ReturnType<typeof useBackups>;
  readonly restores: ReturnType<typeof useRestores>;
  readonly onOpenRestore: (restore: ProjectRestoreOutput) => void;
  readonly names: ReadonlyMap<string, string>;
  readonly actions: BackupRowActions;
}

function Body({ projectId, settled, canCreate, canDownload, canRestore, backups, restores, onOpenRestore, names, actions }: BodyProps): ReactNode {
  if (projectId === undefined) return <EmptyState title={t('projectBackup.page.noProject', 'Choose a project first')} />;
  if (!settled) return <EmptyState title={t('projectBackup.loading', 'Loading')} data-testid="backup-loading" />;
  if (!canCreate) return <NoRights />;
  return (
    <>
      <BackupList
        backups={backups.data ?? []}
        names={names}
        canDownload={canDownload}
        canRestore={canRestore}
        actions={actions}
        isLoading={backups.isLoading}
        error={
          backups.isError
            ? {
                message: faultText(backups.error, t('projectBackup.page.loadFailed', 'The backups could not be loaded.')),
                onRetry: () => void backups.refetch(),
              }
            : undefined
        }
        emptyMessage={t('projectBackup.page.empty', 'There is no backup yet. Choose Back up to make one.')}
      />
      {canRestore ? (
        <RestoreHistory
          projectId={projectId}
          restores={restores.data ?? []}
          names={names}
          isLoading={restores.isLoading}
          error={
            restores.isError
              ? {
                  message: faultText(restores.error, t('projectBackup.history.loadFailed', 'The restores could not be loaded.')),
                  onRetry: () => void restores.refetch(),
                }
              : undefined
          }
          onOpen={onOpenRestore}
        />
      ) : null}
    </>
  );
}

export const ProjectBackupContent = memo(function ProjectBackupContent(): ReactNode {
  const project = useSelectedProjectStore((state) => state.project);
  const projectId = project?.id === undefined ? undefined : String(project.id);
  const permissions = usePermissionSet(projectId);
  const settled = usePermissionSetSettled(projectId);
  const canCreate = permissions.has(PERMISSIONS.projectBackup.create);
  const canRestore = permissions.has(PERMISSIONS.projectBackup.restore);

  const isPlatformAdmin = useAdminAccess();
  const options = useBackupOptions(projectId, canCreate);
  const backups = useBackups(projectId, canCreate);
  const restores = useRestores(projectId, canCreate && canRestore);
  const people = usePeople(projectId, canCreate);
  const actions = useBackupActions(projectId ?? '');
  const flow = useRestoreFlow(projectId ?? '', project?.name ?? '');

  const [createOpen, setCreateOpen] = useState(false);
  const [restoreOpen, setRestoreOpen] = useState(false);
  const [details, setDetails] = useState<ProjectBackupOutput | undefined>(undefined);
  const [openedRestore, setOpenedRestore] = useState<ProjectRestoreOutput | undefined>(undefined);
  const [deleting, setDeleting] = useState<ProjectBackupOutput | undefined>(undefined);
  const [toast, setToast] = useState<ResultToastValue | undefined>(undefined);
  const closeToast = useCallback(() => setToast(undefined), []);

  const rowActions = useBackupRowActions({
    actions,
    flow,
    onToast: setToast,
    onDetails: setDetails,
    onDelete: setDeleting,
    onRestoreOpen: () => setRestoreOpen(true),
  });

  return (
    <SettingsPageTemplate
      title={t('projectBackup.page.title', 'Backup and restore')}
      actions={
        <HeaderButtons
          canCreate={canCreate}
          canRestore={canRestore}
          restoreBusy={flow.busy}
          onCreate={() => {
            actions.create.reset();
            setCreateOpen(true);
          }}
          onRestore={() => {
            if (flow.step === 'job' && !flow.busy) flow.reset();
            setRestoreOpen(true);
          }}
        />
      }
      notices={<RetentionNotice options={options.data} />}
      overlays={
        <>
          <CreateBackupDialog
            open={createOpen}
            onClose={() => setCreateOpen(false)}
            options={options.data}
            settingsHref={isPlatformAdmin ? `${adminPortalUrl()}access?tab=settings#project_backups` : undefined}
            optionsError={options.error}
            submitting={actions.create.isPending}
            submitError={actions.create.error}
            onSubmit={(request) =>
              actions.create.mutate(request, {
                onSuccess: () => {
                  setCreateOpen(false);
                  setToast({ severity: 'success', message: t('projectBackup.toast.started', 'The backup has started.') });
                },
              })
            }
          />
          <RestoreDialog open={restoreOpen} onClose={() => setRestoreOpen(false)} flow={flow} />
          <BackupDetailsDialog backup={details} onClose={() => setDetails(undefined)} />
          <RestoreResultDialog restore={openedRestore} projectId={projectId ?? ''} onClose={() => setOpenedRestore(undefined)} />
          <DeleteBackupDialog
            backup={deleting}
            confirming={actions.remove.isPending}
            error={actions.remove.error}
            onClose={() => setDeleting(undefined)}
            onConfirm={(backup) => actions.remove.mutate(backup.id, { onSuccess: () => setDeleting(undefined) })}
          />
          <ResultToast toast={toast} autoHideDuration={4000} onClose={closeToast} />
        </>
      }
    >
      <Body
        projectId={projectId}
        settled={settled}
        canCreate={canCreate}
        canDownload={permissions.has(PERMISSIONS.projectBackup.download)}
        canRestore={canRestore}
        backups={backups}
        restores={restores}
        onOpenRestore={setOpenedRestore}
        names={people}
        actions={rowActions}
      />
    </SettingsPageTemplate>
  );
});
