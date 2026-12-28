/**
 * Step 3 of a restore (issue 3920): the progress while it runs, then the result
 * with the list of what to connect again, each group with a link to the page of
 * the project the restore wrote to.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import type { BackupCategoryId, ProjectRestoreOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { appPageLink } from '@/shared/lib/projectLink';
import { StatusChip } from '@/shared/ui/status-chip';

import { isActive, percentDone, stateLabel, stateTone } from '../model/backupState';
import { categoryLabel, cannotRestoreText } from '../model/categories';
import { codedFaultText } from '../model/faults';
import type { RestoreFlow } from '../model/useRestoreFlow';
import { ApproveRestoredMemory } from './ApproveRestoredMemory';
import { FailedPartsNotice } from './FailedPartsNotice';
import { FaultNotice } from './FaultNotice';
import { RestoredHistoryButton } from './RestoredHistory';
import { ReconnectListView } from './ReconnectListView';
import { ObjectCounts } from './RestorePreviewFacts';

function NewProjectLink({ job }: { readonly job: ProjectRestoreOutput }): ReactNode {
  const projectId = job.target.project_id;
  if (job.target.mode !== 'new_project' || projectId === undefined || projectId === null) return null;
  const href = appPageLink(`/${encodeURIComponent(projectId)}/agents`);
  if (href === null) return null;
  return (
    <Link href={href} variant="bodyMedium" data-testid="restore-open-new-project">
      {t('projectBackup.job.openNewProject', 'Open the new project')}
    </Link>
  );
}

function Progress({ job, cancelError }: { readonly job: ProjectRestoreOutput; readonly cancelError?: unknown }): ReactNode {
  const percent = percentDone(job.progress);
  return (
    <Box component="output" sx={columnSx} data-testid="restore-progress">
      <LinearProgress
        variant={percent === undefined ? 'indeterminate' : 'determinate'}
        value={percent ?? 0}
        aria-label={t('projectBackup.job.progressLabel', 'Progress of the restore')}
      />
      <Typography variant="bodySmall" sx={mutedSx}>
        {t('projectBackup.job.cancelHint', 'You can cancel until the definitions are written. After that the restore finishes.')}
      </Typography>
      {cancelError === undefined || cancelError === null ? null : (
        <FaultNotice error={cancelError} fallback={t('projectBackup.job.cancelFailed', 'The restore could not be canceled.')} />
      )}
    </Box>
  );
}

function PendingMemory({
  job,
  projectId,
  readProjectId,
}: {
  readonly job: ProjectRestoreOutput;
  readonly projectId: string | undefined;
  readonly readProjectId: string;
}): ReactNode {
  const pending = job.reconnect?.pending_memory ?? 0;
  // Once there was memory to approve the block stays, so the answer of the approval is not lost when the count drops to zero.
  const [shown, setShown] = useState(false);
  if (pending > 0 && !shown) setShown(true);
  if (projectId === undefined || (pending === 0 && !shown)) return null;
  return <ApproveRestoredMemory projectId={projectId} readProjectId={readProjectId} restoreId={job.id} pending={pending} />;
}

function ResultHeader({ job }: { readonly job: ProjectRestoreOutput }): ReactNode {
  if (job.state === 'partial') return <FailedPartsNotice job={job} />;
  return (
    <Alert severity="success">
      {job.target.mode === 'new_project'
        ? t('projectBackup.job.doneNew', 'The restore is done. The objects are in the new project.')
        : t('projectBackup.job.doneThis', 'The restore is done. The objects were added to this project.')}
    </Alert>
  );
}

/** What the file holds and the person did not choose, so the result never differs from the preview in silence. */
function NotChosen({ job }: { readonly job: ProjectRestoreOutput }): ReactNode {
  const rows = job.not_chosen ?? [];
  if (rows.length === 0) return null;
  return (
    <Box data-testid="restore-not-chosen">
      <Typography variant="labelMedium" component="h3">
        {t('projectBackup.job.notChosen', 'In the file, not chosen')}
      </Typography>
      <Box component="ul" sx={linesSx}>
        {rows.map((row) => (
          <Typography key={row.category} component="li" variant="bodySmall">
            {`${categoryLabel(row.category)}: ${row.count.toLocaleString()}`}
          </Typography>
        ))}
      </Box>
    </Box>
  );
}

/** The result of a finished restore: what it made, what it left, and what to connect again. */
function RestoreResult({ job, readProjectId }: { readonly job: ProjectRestoreOutput; readonly readProjectId: string }): ReactNode {
  const projectId = job.target.project_id ?? undefined;
  const skipped = job.skipped ?? [];
  return (
    <Box sx={columnSx} data-testid="restore-result">
      <ResultHeader job={job} />
      <NewProjectLink job={job} />
      <ObjectCounts objects={job.objects ?? []} label={t('projectBackup.job.objectsLabel', 'Objects the restore made, by type')} />
      {skipped.length === 0 ? null : (
        <Box component="ul" sx={linesSx} data-testid="restore-skipped">
          {skipped.map((entry) => (
            <Typography key={`${entry.category}/${entry.reason}`} component="li" variant="bodySmall">
              {`${categoryLabel(entry.category)}: ${cannotRestoreText(entry.reason, entry.count)}`}
            </Typography>
          ))}
        </Box>
      )}
      <NotChosen job={job} />
      {(job.objects ?? []).some((row) => row.type === 'credential' && row.create > 0) ? (
        <Typography variant="bodySmall" sx={mutedSx} data-testid="restore-check-connection">
          {t('projectBackup.job.checkConnection', 'Saved credentials keep the status they had. Use Test connection on each one.')}
        </Typography>
      ) : null}
      <Typography variant="labelMedium" component="h3">
        {t('projectBackup.job.reconnect', 'Connect these again, and switch on what you want to run')}
      </Typography>
      <ReconnectListView reconnect={job.reconnect ?? {}} projectId={projectId} />
      <PendingMemory job={job} projectId={projectId} readProjectId={readProjectId} />
      {projectId !== undefined && job.categories.includes(RUN_HISTORY) ? <RestoredHistoryButton projectId={projectId} /> : null}
    </Box>
  );
}

/** A restore that stopped could not remove every credential it had added: they carry its mark, and a person deletes them. */
function CleanupNotice({ job }: { readonly job: ProjectRestoreOutput }): ReactNode {
  if (job.credentials_cleanup_failed !== true) return null;
  return (
    <Alert severity="warning" data-testid="restore-credentials-cleanup-failed">
      {t(
        'projectBackup.job.credentialsCleanupFailed',
        'The restore did not finish. Some credentials it had added could not be removed. They carry the mark of this restore; delete them on the credentials page.',
      )}
    </Alert>
  );
}

/** The state of one restore job: its chip, the progress while it works, its result, or why it ended. */
export function RestoreJobBody({
  job,
  readProjectId,
  cancelError,
}: {
  readonly job: ProjectRestoreOutput;
  /** The project the restore is listed under: where it is read again. */
  readonly readProjectId: string;
  readonly cancelError?: unknown;
}): ReactNode {
  const reason = job.error_reason === null || job.error_reason === undefined ? undefined : codedFaultText(job.error_reason);
  return (
    <Box sx={columnSx} data-testid="restore-job" data-state={job.state}>
      <StatusChip tone={stateTone(job.state)} label={stateLabel(job.state)} data-testid="restore-job-state" />
      {isActive(job.state) ? <Progress job={job} cancelError={cancelError} /> : null}
      <CleanupNotice job={job} />
      {job.state === 'succeeded' || job.state === 'partial' ? <RestoreResult job={job} readProjectId={readProjectId} /> : null}
      {job.state === 'failed' ? (
        <Alert severity="error" role="alert" data-testid="restore-failed">
          {reason ?? t('projectBackup.job.failed', 'The restore failed.')}
        </Alert>
      ) : null}
      {job.state === 'canceled' ? (
        <Alert severity="info" data-testid="restore-canceled">
          {t('projectBackup.job.canceled', 'The restore was canceled.')}
        </Alert>
      ) : null}
    </Box>
  );
}

export function RestoreJobView({ flow }: { readonly flow: RestoreFlow }): ReactNode {
  const { job } = flow;
  if (job === undefined) {
    return flow.jobError === undefined || flow.jobError === null ? (
      <Typography variant="bodyMedium" component="output" data-testid="restore-job-loading">
        {t('projectBackup.job.starting', 'Starting the restore.')}
      </Typography>
    ) : (
      <FaultNotice error={flow.jobError} fallback={t('projectBackup.job.readFailed', 'The state of the restore could not be read.')} />
    );
  }
  return <RestoreJobBody job={job} readProjectId={flow.projectId} cancelError={flow.cancelError} />;
}

const RUN_HISTORY: BackupCategoryId = 'run_history';
const columnSx = { display: 'flex', flexDirection: 'column', gap: 2 } as const;
const linesSx = { margin: 0, paddingLeft: 3 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
