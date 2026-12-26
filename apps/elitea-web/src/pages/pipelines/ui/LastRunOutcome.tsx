/**
 * The outcome of the run a schedule's or a trigger's last fire started
 * (issue 3552): `last_run_status`, resolved by Main from the run's answer.
 *
 * `last_result` says only that the fire DISPATCHED a run, so the schedule card
 * read "The last run started." whether the run went on to finish or to stop at
 * an approval step. This line says which, and links to the run's chat, where
 * the reason is in full.
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';
import { Link } from '@tanstack/react-router';

import { t } from '@/shared/i18n';
import { chatRoute } from '@/shared/lib/chatAddress';

export interface LastRunFields {
  readonly last_run_status?: string | undefined;
  readonly last_run_error_code?: string | undefined;
  readonly last_run_conversation_uuid?: string | undefined;
}

/** The reasons a failed run names that a person can read without the code. */
function failureText(code: string | undefined): string {
  if (code === 'approval_required_unattended') {
    return t(
      'pages.pipelines.editPipeline.triggers.lastRun.failedApproval',
      'The last run stopped: a step needs an approval, and no person was there to give it (approval_required_unattended).',
    );
  }
  if (code === 'too_many_waiting') {
    return t(
      'pages.pipelines.editPipeline.triggers.lastRun.failedTooManyWaiting',
      'The last run was stopped: too many runs of this trigger already wait for an approval (too_many_waiting).',
    );
  }
  if (code) {
    return t('pages.pipelines.editPipeline.triggers.lastRun.failedCode', 'The last run failed ({{code}}).', { code });
  }
  return t('pages.pipelines.editPipeline.triggers.lastRun.failed', 'The last run failed.');
}

/** The line for a status, or `undefined` for none: an absent or unknown status leaves the fire result alone. */
export function lastRunText(fields: LastRunFields | undefined): string | undefined {
  switch (fields?.last_run_status) {
    case 'running':
      return t('pages.pipelines.editPipeline.triggers.lastRun.running', 'The last run is running.');
    case 'awaiting_approval':
      return t('pages.pipelines.editPipeline.triggers.lastRun.awaitingApproval', 'The last run waits for an approval.');
    case 'succeeded':
      return t('pages.pipelines.editPipeline.triggers.lastRun.succeeded', 'The last run finished.');
    case 'stopped':
      return t('pages.pipelines.editPipeline.triggers.lastRun.stopped', 'The last run was stopped.');
    case 'failed':
      return failureText(fields.last_run_error_code);
    case undefined:
      return undefined;
    default:
      // A status this build does not know: the fire result stays the line.
      return undefined;
  }
}

export function LastRunOutcome(props: {
  readonly projectId: string | undefined;
  readonly fields: LastRunFields | undefined;
  readonly testId: string;
}): ReactNode {
  const { projectId, fields, testId } = props;
  const text = lastRunText(fields);
  if (text === undefined) return null;
  const uuid = fields?.last_run_conversation_uuid;
  return (
    <Typography
      variant="bodySmall"
      color={fields?.last_run_status === 'failed' ? 'error' : 'role.text'}
      data-testid={testId}
      data-status={fields?.last_run_status}
    >
      {text}{' '}
      {projectId !== undefined && uuid && (
        <Link {...chatRoute(projectId, uuid)} data-testid={`${testId}-link`}>
          {t('pages.pipelines.editPipeline.triggers.lastRun.openRun', 'Open the run')}
        </Link>
      )}
    </Typography>
  );
}
