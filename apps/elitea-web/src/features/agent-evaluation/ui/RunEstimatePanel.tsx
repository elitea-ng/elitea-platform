/**
 * The estimate of the run the form describes, and what is left of the
 * project's monthly budget, above the start button (issue 4136).
 *
 * Every figure names what it is based on. Where there is no basis the panel
 * says so in words; it never prints a zero for something nobody measured.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalRun } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { formatCost, formatCount } from '../lib/insightsFormat';
import type { BudgetRoom } from '../lib/projectBudget';
import {
  type EstimateRange,
  type EstimateRequest,
  type EstimateState,
  type RunEstimate,
} from '../lib/runEstimate';
import { UNPRICED } from '../lib/settledCost';
import { useBudgetRoom, useRunEstimate } from '../model/useRunEstimate';

const panelSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 0.5 };
const mutedSx: SxProps<Theme> = { color: 'role.textMuted' };

function withRange(text: string, range: EstimateRange | undefined, format: (value: number) => string): string {
  if (range === undefined) return text;
  return `${text} · ${t('features.agentEvaluation.estimate.range', 'Range {{low}}–{{high}} over {{runs}} runs', {
    low: format(range.low),
    high: format(range.high),
    runs: range.runs,
  })}`;
}

function costText(estimate: RunEstimate): string {
  if (estimate.cost === undefined) {
    const { state, reason } = estimate.basisCost;
    if (state === 'settling') {
      return t(
        'features.agentEvaluation.estimate.costSettling',
        'Estimated cost: Unknown until the billed cost of run {{run}} is settled.',
        { run: estimate.basisRunId },
      );
    }
    if (state === 'unknown' && reason !== UNPRICED) {
      return t(
        'features.agentEvaluation.estimate.costNotBilled',
        'Estimated cost: Unknown. The billed cost of run {{run}} is unknown.',
        { run: estimate.basisRunId },
      );
    }
    return t(
      'features.agentEvaluation.estimate.costUnknown',
      'Estimated cost: Unknown. Run {{run}} made a model call that has no price.',
      { run: estimate.basisRunId },
    );
  }
  return withRange(
    t('features.agentEvaluation.estimate.cost', 'Estimated {{cost}}', { cost: formatCost(estimate.cost) }),
    estimate.costRange,
    formatCost,
  );
}

function basisText(estimate: RunEstimate): string {
  const parts = [
    t('features.agentEvaluation.estimate.cases', '{{cases}} case(s)', { cases: estimate.caseCount }),
    t('features.agentEvaluation.estimate.basedOn', 'based on run {{run}}', { run: estimate.basisRunId }),
    estimate.judged
      ? t('features.agentEvaluation.estimate.agentAndJudge', 'agent + judge')
      : t('features.agentEvaluation.estimate.agentOnly', 'agent only'),
  ];
  if (estimate.otherVersion) {
    parts.push(t('features.agentEvaluation.estimate.otherVersion', 'that run used another version of the agent'));
  }
  return parts.join(' · ');
}

/** Why there is no estimate; `undefined` when there is one, or nothing to say yet. */
function noEstimateText(kind: EstimateState['kind']): string | undefined {
  switch (kind) {
    case 'noRuns':
      return t(
        'features.agentEvaluation.estimate.noRuns',
        'No estimate is available: no recent finished run of this agent used this dataset, way of running a case and AI dimensions.',
      );
    case 'forbidden':
      return t(
        'features.agentEvaluation.estimate.forbidden',
        'No estimate is available: the usage of earlier runs needs the analytics permission.',
      );
    case 'noUsage':
      return t(
        'features.agentEvaluation.estimate.noUsage',
        'No estimate is available: the usage of the earlier runs could not be read or was not recorded.',
      );
    case 'incomplete':
    case 'loading':
    case 'ready':
      return undefined;
  }
}

function EstimateLines({ state }: { readonly state: EstimateState }): ReactNode {
  if (state.kind !== 'ready') {
    const reason = noEstimateText(state.kind);
    return reason === undefined ? null : (
      <Typography variant="bodySmall" sx={mutedSx} data-testid="run-estimate-none">
        {reason}
      </Typography>
    );
  }
  const { estimate } = state;
  return (
    <>
      <Typography variant="bodyMedium" data-testid="run-estimate-cost">
        {costText(estimate)}
      </Typography>
      <Typography variant="bodySmall" data-testid="run-estimate-tokens">
        {withRange(
          t('features.agentEvaluation.estimate.tokens', 'Estimated {{tokens}} tokens', {
            tokens: formatCount(estimate.tokens),
          }),
          estimate.tokenRange,
          formatCount,
        )}
      </Typography>
      <Typography variant="bodySmall" sx={mutedSx} data-testid="run-estimate-basis">
        {basisText(estimate)}
      </Typography>
    </>
  );
}

function budgetText(room: BudgetRoom): string | undefined {
  switch (room.kind) {
    case 'hidden':
      return undefined;
    case 'unlimited':
      return t('features.agentEvaluation.estimate.budgetUnlimited', 'No monthly project budget is enforced.');
    case 'unreadable':
      return t(
        'features.agentEvaluation.estimate.budgetUnreadable',
        'Remaining project budget: Unknown. The budget could not be read.',
      );
    case 'unknown':
      return t(
        'features.agentEvaluation.estimate.budgetUnknown',
        'Remaining project budget: Unknown. No spend is recorded for this month.',
      );
    case 'known':
      return t('features.agentEvaluation.estimate.budgetRemaining', 'Remaining project budget: {{amount}}', {
        amount: formatCost(room.remaining),
      });
  }
}

/** Why this run may not fit the budget; `undefined` when it fits or nobody can say. */
function overBudgetText(room: BudgetRoom, cost: number | undefined): string | undefined {
  if (room.kind !== 'known') return undefined;
  if (room.remaining <= 0) {
    return t(
      'features.agentEvaluation.estimate.budgetUsedUp',
      'The monthly budget is used up. A new run is refused.',
    );
  }
  if (cost === undefined || cost <= room.remaining) return undefined;
  return t(
    'features.agentEvaluation.estimate.overBudget',
    'The estimate is over the remaining monthly budget.',
  );
}

export interface RunEstimatePanelProps {
  readonly projectId: string | undefined;
  /** The agent's runs, newest first; `undefined` until they are read. */
  readonly runs: readonly EvalRun[] | undefined;
  /** `undefined` while the form is not complete: there is nothing to estimate yet. */
  readonly request: EstimateRequest | undefined;
}

export function RunEstimatePanel({ projectId, runs, request }: RunEstimatePanelProps): ReactNode {
  const state = useRunEstimate(projectId, runs, request);
  const room = useBudgetRoom(projectId, runs);
  const budget = budgetText(room);
  const over = overBudgetText(room, state.kind === 'ready' ? state.estimate.cost : undefined);
  return (
    <Box sx={panelSx} data-testid="run-estimate">
      <EstimateLines state={state} />
      {budget !== undefined && (
        <Typography variant="bodySmall" data-testid="run-budget-remaining">
          {budget}
        </Typography>
      )}
      {over !== undefined && (
        <Typography component="output" variant="bodySmall" color="error" data-testid="run-budget-over">
          {over}
        </Typography>
      )}
    </Box>
  );
}
