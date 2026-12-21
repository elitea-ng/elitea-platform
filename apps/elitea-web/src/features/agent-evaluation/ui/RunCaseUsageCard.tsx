/**
 * What each case of a run used (issue 4163): the agent and the judge apart, the
 * billed cost with its state, and, for an agent run whose steps name their
 * agent, one row per agent. The rows add up to the case, and the cases add up to
 * the run (see the Consumption card).
 *
 * Every case of the run has a row, also one that timed out. A case the gateway
 * recorded no call for reads "not recorded", never 0.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { AnalyticsEvaluationAgent, AnalyticsEvaluationCase, AnalyticsEvaluationRun, EvalRunResult } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { formatBilled, formatCost, formatCount } from '../lib/insightsFormat';
import { caseUsageRows, type CaseUsageRow } from '../lib/caseUsage';
import { costOf, usdOfNano } from '../lib/settledCost';

const cardSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: 1,
  padding: 1.5,
  border: (theme) => `1px solid ${theme.vars.palette.divider}`,
  borderRadius: (theme) => theme.vars.shape.radiusMd,
};
const rowSx: SxProps<Theme> = { display: 'flex', gap: 2, flexWrap: 'wrap', alignItems: 'baseline' };

function tokensText(tokens: number): string {
  return t('features.agentEvaluation.insights.tokens', '{{tokens}} tokens', { tokens: formatCount(tokens) });
}

function splitText(usage: { readonly prompt_tokens: number; readonly completion_tokens: number }): string {
  return t('features.agentEvaluation.caseUsage.agentTokens', '{{input}} input, {{output}} output tokens', {
    input: formatCount(usage.prompt_tokens),
    output: formatCount(usage.completion_tokens),
  });
}

function RoleUsage({ usage, role }: { readonly usage: AnalyticsEvaluationCase; readonly role: 'agent' | 'judge' }): ReactNode {
  const figures = usage[role];
  const cost = costOf(role === 'agent' ? usage.agent_settlement : usage.judge_settlement, figures);
  return (
    <Box sx={rowSx} data-testid={`case-usage-${role}-${usage.case_id}`}>
      <Typography variant="bodySmall">
        {role === 'agent' ? t('features.agentEvaluation.insights.agent', 'Agent') : t('features.agentEvaluation.insights.judge', 'Judge')}
      </Typography>
      <Typography variant="bodySmall">{tokensText(figures.total_tokens)}</Typography>
      <Typography variant="bodySmall" color="role.text">
        {splitText(figures)}
      </Typography>
      <Typography variant="bodySmall">{formatBilled(cost)}</Typography>
      <Typography variant="bodySmall" color="role.text">
        {t('features.agentEvaluation.insights.calls', '{{calls}} call(s)', { calls: formatCount(figures.llm_calls) })}
      </Typography>
    </Box>
  );
}

function agentLabel(agent: AnalyticsEvaluationAgent): string {
  if (agent.agent_depth === undefined) return t('features.agentEvaluation.caseUsage.unnamedCalls', 'Calls that no step names');
  if (agent.agent_depth === 0) return t('features.agentEvaluation.caseUsage.ownAgent', 'The agent itself');
  return agent.agent_name === undefined
    ? t('features.agentEvaluation.trajectory.subAgentUnnamed', 'Sub-agent')
    : t('features.agentEvaluation.trajectory.subAgent', 'Sub-agent {{name}}', { name: agent.agent_name });
}

function AgentRow({ agent }: { readonly agent: AnalyticsEvaluationAgent }): ReactNode {
  return (
    <Box component="li" sx={rowSx}>
      <Typography variant="bodySmall">{agentLabel(agent)}</Typography>
      {agent.models.length > 0 && (
        <Typography variant="bodySmall" color="role.text">
          {agent.models.join(', ')}
        </Typography>
      )}
      <Typography variant="bodySmall">
        {t('features.agentEvaluation.caseUsage.agentCounts', '{{llm}} model call(s), {{tools}} tool call(s)', {
          llm: formatCount(agent.llm_calls),
          tools: formatCount(agent.tool_calls),
        })}
      </Typography>
      <Typography variant="bodySmall">
        {splitText(agent)}
      </Typography>
      {agent.billed_nano_usd !== undefined && <Typography variant="bodySmall">{formatCost(usdOfNano(agent.billed_nano_usd))}</Typography>}
    </Box>
  );
}

function CaseRow({ row }: { readonly row: CaseUsageRow }): ReactNode {
  const { usage, caseId } = row;
  const agents = usage?.by_agent ?? [];
  return (
    <Box component="details" data-testid={`case-usage-${caseId}`}>
      <Box component="summary" sx={rowSx}>
        <Typography variant="bodyMedium" component="span" sx={{ maxWidth: '24rem' }} noWrap>
          {row.input ?? caseId}
        </Typography>
        <Typography variant="bodySmall" component="span" data-testid={`case-usage-total-${caseId}`}>
          {usage === undefined
            ? t('features.agentEvaluation.caseUsage.noCalls', 'No model call was recorded')
            : tokensText(usage.agent.total_tokens + usage.judge.total_tokens)}
        </Typography>
        {row.timedOut && (
          <Typography variant="bodySmall" color="error" component="span">
            {t('features.agentEvaluation.trajectory.timedOut', 'ended at the time limit')}
          </Typography>
        )}
      </Box>
      {usage !== undefined && (
        <>
          <RoleUsage usage={usage} role="agent" />
          {agents.length > 0 && (
            <Box component="ul" sx={{ margin: 0, paddingLeft: 2.5 }} data-testid={`case-usage-agents-${caseId}`}>
              {agents.map((agent) => (
                <AgentRow key={`${agent.agent_depth ?? ''}/${agent.agent_name ?? ''}`} agent={agent} />
              ))}
            </Box>
          )}
          <RoleUsage usage={usage} role="judge" />
        </>
      )}
    </Box>
  );
}

export interface RunCaseUsageCardProps {
  readonly analytics: AnalyticsEvaluationRun | undefined;
  readonly results: readonly EvalRunResult[];
}

export function RunCaseUsageCard({ analytics, results }: RunCaseUsageCardProps): ReactNode {
  const rows = caseUsageRows(results, analytics);
  if (rows.length === 0) return null;
  return (
    <Box sx={cardSx} data-testid="run-case-usage">
      <Typography variant="labelMedium">{t('features.agentEvaluation.caseUsage.title', 'Usage per case')}</Typography>
      {analytics?.by_case_truncated === true && (
        <Typography variant="bodySmall" color="role.text" data-testid="run-case-usage-truncated">
          {t('features.agentEvaluation.caseUsage.truncated', 'The run has too many cases to list them all: these rows do not add up to the run.')}
        </Typography>
      )}
      {rows.map((row) => (
        <CaseRow key={row.caseId} row={row} />
      ))}
    </Box>
  );
}
