import type { ReactNode } from 'react';
import { useCallback, useEffect, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import FormControlLabel from '@mui/material/FormControlLabel';
import Switch from '@mui/material/Switch';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { ThreadTargetLine } from '@/entities/thread-target';
import { t } from '@/shared/i18n';
import type { PipelineSchedule } from '@/shared/api/generated/model';
import { browserTimeZone, CronField, formatInTimeZone, parseCronExpression, storedTimeZone, TimeZoneField } from '@/shared/ui/cron';

import { ApprovalRuleField, type ApprovalRule } from './ApprovalRuleField';
import { LastRunOutcome, lastRunText } from './LastRunOutcome';

/** The reference's own default for a pipeline schedule: weekly, Saturday at midnight. */
const DEFAULT_CRON = '0 0 * * 6';

const rowSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: '0.5rem' };
const actionsSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: '0.5rem', alignItems: 'center' };

/**
 * The last-fire outcomes the backend's `last_result` column may hold. The set
 * is CLOSED there (a CHECK constraint), and it is closed here for the reason
 * that makes the column worth having: an unmapped value would render as
 * nothing at all, which is the empty state this feature exists to remove.
 */
function lastResultText(result: string | undefined, detail: string | undefined): string | undefined {
  switch (result) {
    case 'dispatched':
      return t('pages.pipelines.editPipeline.triggers.schedule.resultDispatched', 'The last run started.');
    case 'skipped_overlap':
      return t(
        'pages.pipelines.editPipeline.triggers.schedule.resultOverlap',
        'Skipped: the previous run had not finished.',
      );
    case 'skipped_unauthorized':
      return t(
        'pages.pipelines.editPipeline.triggers.schedule.resultUnauthorized',
        'Skipped: the schedule author can no longer run agents in this project.',
      );
    case 'skipped_thread_busy':
      return t('pages.pipelines.editPipeline.triggers.schedule.resultThreadBusy', 'Skipped: the thread was busy');
    case 'skipped_missing_version':
      return t(
        'pages.pipelines.editPipeline.triggers.schedule.resultMissing',
        'Skipped: this pipeline version is gone.',
      );
    case 'failed':
      return t('pages.pipelines.editPipeline.triggers.schedule.resultFailed', 'The last run could not start.');
    case undefined:
      return undefined;
    default:
      // A value the backend added and this build does not know. Showing its
      // DETAIL is better than showing nothing: an unmapped outcome would
      // otherwise render as the empty state this column exists to remove.
      return detail;
  }
}

/** The schedule, when its run outcome is the latest fire's (issue 3552): a skipped or failed fire keeps an older last_execution_id. */
function dispatchedRun(schedule: PipelineSchedule | undefined): PipelineSchedule | undefined {
  return schedule?.configured === true && schedule.last_result === 'dispatched' ? schedule : undefined;
}

/** The two read-only lines under the editor, split out to keep the card inside the §3.5 complexity budget. */
function ScheduleStatus(props: {
  readonly projectId: string | undefined;
  readonly schedule: PipelineSchedule | undefined;
  readonly outcome: string | undefined;
}): ReactNode {
  const { schedule } = props;
  // Issue 3552: once the run's own outcome is known, "The last run started." says less than it does.
  const run = dispatchedRun(schedule);
  const outcome = lastRunText(run) === undefined ? props.outcome : undefined;
  const nextRun = schedule?.configured === true ? schedule.next_run : undefined;
  return (
    <>
      {typeof nextRun === 'string' && (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="pipeline-schedule-next-run">
          {t('pages.pipelines.editPipeline.triggers.schedule.nextRun', 'Next run: {{when}}', {
            when: formatInTimeZone(nextRun, storedTimeZone(schedule?.timezone)),
          })}
        </Typography>
      )}
      {outcome !== undefined && (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="pipeline-schedule-last-result">
          {outcome}
        </Typography>
      )}
      <LastRunOutcome projectId={props.projectId} fields={run} testId="pipeline-schedule-last-run" />
    </>
  );
}

interface ScheduleActionsProps {
  readonly canSave: boolean;
  readonly canRemove: boolean;
  readonly configured: boolean;
  readonly onSave: () => void;
  readonly onRemove: () => void;
}

function ScheduleActions(props: ScheduleActionsProps): ReactNode {
  return (
    <Box sx={actionsSx}>
      <Button
        variant="contained"
        size="small"
        disabled={!props.canSave}
        onClick={props.onSave}
        data-testid="pipeline-schedule-save"
      >
        {t('pages.pipelines.editPipeline.triggers.schedule.save', 'Save schedule')}
      </Button>
      {props.configured && (
        <Button
          variant="outlined"
          color="error"
          size="small"
          disabled={!props.canRemove}
          onClick={props.onRemove}
          data-testid="pipeline-schedule-remove"
        >
          {t('pages.pipelines.editPipeline.triggers.schedule.remove', 'Remove schedule')}
        </Button>
      )}
    </Box>
  );
}

export interface EditPipelineScheduleCardProps {
  /** The project: a `workspace_thread` target links to its thread's conversation. */
  readonly projectId?: string | undefined;
  readonly schedule: PipelineSchedule | undefined;
  readonly isBusy: boolean;
  readonly isReadOnly: boolean;
  /** The pipeline holds a HITL/Printer node or an interrupt: a scheduled run would stall at it. Warns; never blocks. */
  readonly hasInteractiveElements?: boolean | undefined;
  /** `timezone` is the IANA zone the cron runs in (issue 3782); `approval` is absent when the person did not choose one. */
  readonly onSave: (cron: string, active: boolean, timezone: string, approval: ApprovalRule | undefined) => void;
  readonly onRemove: () => void;
}

/**
 * The cron schedule — issue 193.
 *
 * ## The next-run preview comes from the SERVER
 *
 * `next_run` is computed by the same parser that will fire the row, so the
 * preview cannot disagree with the behaviour. `CronField`'s own prose preview
 * ("At 00:00, only on Saturday") is shown as well and answers a different
 * question — what the expression MEANS — which is what a person editing it
 * needs before they save.
 *
 * ## Who it runs as is stated, not implied
 *
 * A scheduled run executes as the person who last saved the schedule, and
 * their permission is re-checked every time it fires. That is a surprising
 * enough rule that the card says it, rather than leaving a person to discover
 * it when a colleague's schedule stops firing.
 */
export function EditPipelineScheduleCard(props: EditPipelineScheduleCardProps): ReactNode {
  const { schedule, isBusy, isReadOnly, onSave, onRemove } = props;

  const [cron, setCron] = useState(DEFAULT_CRON);
  const [active, setActive] = useState(false);
  // A new schedule defaults to the browser's zone; a stored one shows its own,
  // and UTC when it has none (issue 3782).
  const [timezone, setTimezone] = useState(browserTimeZone);
  // Only a choice made here is saved: without one the stored value, or the
  // platform default, stays (issue 4082).
  const [approval, setApproval] = useState<ApprovalRule | undefined>(undefined);

  // The stored schedule seeds the editor ONCE it arrives. Without the guard a
  // refetch mid-edit would discard what the person had typed.
  const storedCron = schedule?.cron;
  const storedActive = schedule?.active;
  const storedZone = schedule?.configured === true ? storedTimeZone(schedule.timezone) : undefined;
  useEffect(() => {
    if (typeof storedCron === 'string' && storedCron !== '') setCron(storedCron);
    if (typeof storedActive === 'boolean') setActive(storedActive);
    if (storedZone !== undefined) setTimezone(storedZone);
  }, [storedCron, storedActive, storedZone]);

  const parsed = parseCronExpression(cron);
  const onSaveClick = useCallback(() => onSave(cron, active, timezone, approval), [onSave, cron, active, timezone, approval]);

  const disabled = isBusy || isReadOnly;
  const configured = schedule?.configured === true;
  const outcome = lastResultText(schedule?.last_result, schedule?.last_result_detail);

  return (
    <Box sx={rowSx} data-testid="pipeline-schedule-card">
      <Typography variant="bodyMedium" color="role.textMuted">
        {t(
          'pages.pipelines.editPipeline.triggers.schedule.description',
          'The platform runs this pipeline version on a schedule, as the person who last saved it.',
        )}
      </Typography>

      <CronField value={cron} onChange={setCron} disabled={disabled} id="pipeline-schedule-cron" />

      <TimeZoneField value={timezone} onChange={setTimezone} disabled={disabled} id="pipeline-schedule-timezone" />

      <ApprovalRuleField
        value={approval}
        storedValue={schedule?.on_approval_required}
        onChange={setApproval}
        disabled={disabled}
      />

      <FormControlLabel
        control={
          <Switch
            checked={active}
            disabled={disabled}
            onChange={(_event, checked) => setActive(checked)}
            slotProps={{ input: { 'aria-label': t('pages.pipelines.editPipeline.triggers.schedule.enable', 'Enabled') } }}
          />
        }
        label={t('pages.pipelines.editPipeline.triggers.schedule.enable', 'Enabled')}
      />

      {props.hasInteractiveElements === true && (
        <Alert severity="warning" data-testid="pipeline-schedule-interactive-warning">
          {t(
            'pages.pipelines.editPipeline.triggers.schedule.interactiveWarning',
            'This pipeline has a human-input (HITL) or Printer node, or an interrupt. A scheduled run has nobody to answer it and will stall there. You can still save the schedule.',
          )}
        </Alert>
      )}

      <ThreadTargetLine projectId={props.projectId} target={schedule} testId="pipeline-schedule-thread" />

      <ScheduleStatus projectId={props.projectId} schedule={schedule} outcome={outcome} />

      <ScheduleActions
        canSave={!disabled && parsed.ok}
        canRemove={!disabled}
        configured={configured}
        onSave={onSaveClick}
        onRemove={onRemove}
      />
    </Box>
  );
}
