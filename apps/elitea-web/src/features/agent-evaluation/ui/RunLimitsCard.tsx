/**
 * The run limits of a finished run, one verdict each (issue 4157): the limit,
 * what the agent used against it, and Over limit / Within / Unknown, with a
 * badge that names every limit the run is over.
 *
 * The verdicts are derived in `lib/runLimits.ts` from data the run already
 * returns. A limit whose figure cannot be read says Unknown; it is never Within.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

import { formatCost, formatCount } from '../lib/insightsFormat';
import type { LimitKey, LimitRow, LimitVerdict } from '../lib/runLimits';

const cardSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  padding: 1.5,
  border: (theme) => `1px solid ${theme.vars.palette.divider}`,
  borderRadius: (theme) => theme.vars.shape.radiusMd,
};
const rowSx: SxProps<Theme> = { display: 'flex', alignItems: 'baseline', gap: 2, flexWrap: 'wrap' };

function limitName(key: LimitKey): string {
  switch (key) {
    case 'tokensPerCase':
      return t('features.agentEvaluation.insights.limitTokensPerCase', 'Per case · tokens');
    case 'costPerCase':
      return t('features.agentEvaluation.insights.limitCostPerCase', 'Per case · cost');
    case 'tokensPerRun':
      return t('features.agentEvaluation.insights.limitTokensPerRun', 'Per run · tokens');
    case 'costPerRun':
      return t('features.agentEvaluation.insights.limitCostPerRun', 'Per run · cost');
  }
}

function isCost(key: LimitKey): boolean {
  return key === 'costPerCase' || key === 'costPerRun';
}

function amount(key: LimitKey, value: number | undefined): string {
  if (value === undefined) return t('features.agentEvaluation.insights.notRecorded', 'not recorded');
  return isCost(key) ? formatCost(value) : t('features.agentEvaluation.insights.tokens', '{{tokens}} tokens', { tokens: formatCount(value) });
}

function verdictLabel(verdict: LimitVerdict): string {
  switch (verdict) {
    case 'over':
      return t('features.agentEvaluation.insights.limitOver', 'Over limit');
    case 'within':
      return t('features.agentEvaluation.insights.limitWithin', 'Within');
    case 'unknown':
      return t('features.agentEvaluation.insights.limitUnknown', 'Unknown');
  }
}

function detailOf(row: LimitRow): string | undefined {
  if (row.settling) return t('features.agentEvaluation.insights.limitSettling', 'The billed cost is still settling');
  if (row.casesOver !== undefined && row.cases !== undefined) {
    const over = t('features.agentEvaluation.insights.casesOver', '{{over}} of {{total}} cases over', { over: row.casesOver, total: row.cases });
    return row.casesUnknown !== undefined && row.casesUnknown > 0
      ? t('features.agentEvaluation.insights.casesOverUnknown', '{{over}} of {{total}} cases over; {{count}} with an unknown cost', {
          over: row.casesOver,
          total: row.cases,
          count: row.casesUnknown,
        })
      : over;
  }
  if (row.used === undefined) return undefined;
  const used = t('features.agentEvaluation.insights.usedAmount', 'Used {{amount}}', { amount: amount(row.key, row.used) });
  return row.reportedOnly
    ? t('features.agentEvaluation.insights.usedReportedOnly', 'Used {{amount}}; reported only', { amount: amount(row.key, row.used) })
    : used;
}

function LimitRowView({ row }: { readonly row: LimitRow }): ReactNode {
  const detail = detailOf(row);
  return (
    <Box sx={rowSx} data-testid={`run-limit-${row.key}`}>
      <Typography variant="bodyMedium" sx={{ minWidth: '8rem' }}>
        {limitName(row.key)}
      </Typography>
      <Typography variant="bodyMedium">{amount(row.key, row.limit)}</Typography>
      {detail !== undefined && (
        <Typography variant="bodySmall" color="role.text">
          {detail}
        </Typography>
      )}
      <span data-testid={`run-limit-verdict-${row.key}`}>
        <StatusChip variant="chip" tone={row.verdict === 'over' ? 'danger' : 'neutral'} label={verdictLabel(row.verdict)} />
      </span>
    </Box>
  );
}

export function RunLimitsCard({ rows }: { readonly rows: readonly LimitRow[] }): ReactNode {
  if (rows.length === 0) return null;
  const over = rows.filter((row) => row.verdict === 'over');
  return (
    <Box sx={cardSx} data-testid="run-limits">
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
        <Typography variant="labelMedium">{t('features.agentEvaluation.insights.runLimits', 'Run limits')}</Typography>
        {over.length > 0 && (
          <span data-testid="run-limits-over">
            <StatusChip
              variant="chip"
              tone="danger"
              label={t('features.agentEvaluation.insights.overBudget', 'Over budget: {{limits}}', {
                limits: over.map((row) => limitName(row.key)).join(', '),
              })}
            />
          </span>
        )}
      </Box>
      {rows.map((row) => (
        <LimitRowView key={row.key} row={row} />
      ))}
      <Typography variant="bodySmall" color="role.text">
        {t(
          'features.agentEvaluation.insights.limitsNote',
          'Each limit is judged on its own, on the agent’s calls only (not the judge’s). A limit counts as over when the figure is at or above it. A cost limit is judged on the billed cost: it is Unknown while the cost is settling, and when the billed cost cannot be determined. The run itself stops on the estimated cost.',
        )}
      </Typography>
    </Box>
  );
}
