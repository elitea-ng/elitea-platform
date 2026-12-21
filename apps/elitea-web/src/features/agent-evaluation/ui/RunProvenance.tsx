/**
 * What a run says about how it came to be and how its numbers were made:
 * who started it (issues 4132), which rule produced its headline (4146) and
 * which limit it reached or could not check (4143).
 *
 * The trigger, the headline rule and the unchecked limit are read defensively:
 * the contract does not describe the last two yet, and a field a server
 * predating them does not send must read as "not said", never as a default.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { EvalRun } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

import { headlineRuleOf } from '../lib/scorecardSummary';

const mutedSx = { color: 'role.textMuted' } as const;
const warnSx = { color: 'role.warning' } as const;

/**
 * Whether the scheduler started the run. The scheduled re-evaluation of a
 * released agent stores the contract's `offline_batch` trigger; a run a person
 * started is `on_demand`.
 */
function isScheduled(run: EvalRun): boolean {
  return run.trigger_type === 'offline_batch';
}

/** "Scheduled" for a run the schedule started, "On demand" for one a person started. */
export function RunTriggerBadge(props: { readonly run: EvalRun }): ReactNode {
  const { run } = props;
  if (run.trigger_type === undefined) return null;
  const scheduled = isScheduled(run);
  const explanation = scheduled
    ? t('features.agentEvaluation.runs.triggerScheduledHint', 'Started by the scheduled evaluation')
    : t('features.agentEvaluation.runs.triggerOnDemandHint', 'Started by a person');
  return (
    <Box component="span" title={explanation} data-testid={`evaluation-run-trigger-${run.id}`}>
      <StatusChip
        variant="chip"
        tone={scheduled ? 'info' : 'neutral'}
        label={
          scheduled
            ? t('features.agentEvaluation.runs.triggerScheduled', 'Scheduled')
            : t('features.agentEvaluation.runs.triggerOnDemand', 'On demand')
        }
      />
    </Box>
  );
}

/** Which rule produced the headline of this run. */
export function HeadlineRuleNote(props: { readonly run: EvalRun }): ReactNode {
  return (
    <Typography variant="bodySmall" sx={mutedSx} data-testid="scorecard-headline-rule">
      {headlineRuleOf(props.run) === 'weighted'
        ? t(
            'features.agentEvaluation.scorecard.headlineRuleWeighted',
            'Weighted by the dimension weights: each case is scored by its weighted mean, and the headline is the mean of the cases.',
          )
        : t(
            'features.agentEvaluation.scorecard.headlineRulePlain',
            'The plain mean of every score. This run started before dimension weights applied to the headline, so they are not used here.',
          )}
    </Typography>
  );
}

/** The run limit a run reached, and the cost limit it could not check. */
export function RunLimitNotes(props: { readonly run: EvalRun }): ReactNode {
  const { run } = props;
  const unchecked: unknown = (run as { readonly limit_unchecked?: unknown }).limit_unchecked;
  const reached = run.limit_reached ?? '';
  return (
    <>
      {reached !== '' && (
        <Typography variant="bodySmall" sx={warnSx} data-testid={`evaluation-run-limit-${run.id}`}>
          {reached === 'cost'
            ? t('features.agentEvaluation.runs.costLimitReached', 'Cost limit reached')
            : t('features.agentEvaluation.runs.tokenLimitReached', 'Token limit reached')}
        </Typography>
      )}
      {unchecked === 'cost' && (
        <Typography variant="bodySmall" sx={warnSx} data-testid={`evaluation-run-limit-unchecked-${run.id}`}>
          {t(
            'features.agentEvaluation.runs.costLimitUnchecked',
            'Cost limit not checked: a model call of this run has no price in the catalogue, so its cost is unknown.',
          )}
        </Typography>
      )}
    </>
  );
}
