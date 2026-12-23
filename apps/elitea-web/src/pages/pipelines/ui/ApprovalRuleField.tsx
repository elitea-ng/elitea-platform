import type { ReactNode } from 'react';

import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';
import type { PipelineScheduleUpdate } from '@/shared/api/generated/model';

export type ApprovalRule = NonNullable<PipelineScheduleUpdate['on_approval_required']>;

const RULES: readonly ApprovalRule[] = ['fail', 'skip', 'notify_and_wait'];

function ruleLabel(rule: ApprovalRule): string {
  switch (rule) {
    case 'fail':
      return t('pages.pipelines.editPipeline.triggers.schedule.approval.fail', 'End the run');
    case 'skip':
      return t('pages.pipelines.editPipeline.triggers.schedule.approval.skip', 'Skip the step and continue');
    case 'notify_and_wait':
      return t('pages.pipelines.editPipeline.triggers.schedule.approval.notifyAndWait', 'Notify me and wait');
  }
}

export interface ApprovalRuleFieldProps {
  /** The choice made here, not saved yet. */
  readonly value: ApprovalRule | undefined;
  /** The rule that applies now; `undefined` before the schedule is saved, when the server names none. */
  readonly storedValue: ApprovalRule | undefined;
  readonly onChange: (rule: ApprovalRule) => void;
  readonly disabled: boolean;
}

/** What an unattended run does at a step that needs a person's approval (issue 4082). */
export function ApprovalRuleField(props: ApprovalRuleFieldProps): ReactNode {
  const shown = props.value ?? props.storedValue;
  return (
    <TextField
      select
      size="small"
      id="pipeline-schedule-approval"
      sx={{ minWidth: 260 }}
      label={t('pages.pipelines.editPipeline.triggers.schedule.approval.label', 'When a step needs an approval')}
      helperText={t(
        'pages.pipelines.editPipeline.triggers.schedule.approval.help',
        'Nobody is there to approve a step of a scheduled run. A scheduled run never approves a step by itself.',
      )}
      value={shown ?? ''}
      disabled={props.disabled}
      onChange={(event) => {
        const next = RULES.find((rule) => rule === event.target.value);
        if (next !== undefined) props.onChange(next);
      }}
      slotProps={{
        htmlInput: { 'data-testid': 'pipeline-schedule-approval' },
        inputLabel: { shrink: true },
        select: { displayEmpty: true },
      }}
    >
      {shown === undefined ? (
        <MenuItem value="" disabled>
          {t('pages.pipelines.editPipeline.triggers.schedule.approval.default', 'Platform default')}
        </MenuItem>
      ) : null}
      {RULES.map((rule) => (
        <MenuItem key={rule} value={rule}>
          {ruleLabel(rule)}
        </MenuItem>
      ))}
    </TextField>
  );
}
