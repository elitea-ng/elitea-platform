/**
 * The Analytics page of one evaluation run (issue 4144): what the run cost, the
 * tokens it used, the tools it called and how its calls went.
 *
 * The usage has its own permission. A person without it gets the reason and no
 * figure, on this page as on the scorecard.
 */
import type { ReactNode, SyntheticEvent } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { AnalyticsEvaluationRun, EvalRun } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';
import { ShortIds } from '@/shared/ui/IdText';

import { gapOf, gapText } from '../lib/analyticsGap';
import { isRunOfOtherAgent } from '../lib/runOwner';
import { runLabels, runTitle, type VersionName } from '../lib/runLabels';
import { isRunTerminal, useEvalDatasets, useEvalRun } from '../model/useEvalRuns';
import { useEvalSuites } from '../model/useEvalSuites';
import { useEvaluationPermissions } from '../model/useEvaluationPermissions';
import { useRunAnalytics } from '../model/useRunInsights';
import { HealthTab, ToolsTab } from './analytics/ActivityTabs';
import { CostsTab, TokensTab } from './analytics/UsageTabs';
import type { AgentId } from '@elitea/client-core/ids';

const RUN_ANALYTICS_TABS = ['costs', 'tokens', 'tools', 'health'] as const;
type RunAnalyticsTab = (typeof RUN_ANALYTICS_TABS)[number];

/** The tab an address names; Costs for none, or for one that does not exist. */
function tabOf(value: string | undefined): RunAnalyticsTab {
  return RUN_ANALYTICS_TABS.find((tab) => tab === value) ?? 'costs';
}

function tabLabel(tab: RunAnalyticsTab): string {
  switch (tab) {
    case 'costs':
      return t('features.agentEvaluation.analytics.tabCosts', 'Costs');
    case 'tokens':
      return t('features.agentEvaluation.analytics.tabTokens', 'Tokens');
    case 'tools':
      return t('features.agentEvaluation.analytics.tabTools', 'Tools');
    case 'health':
      return t('features.agentEvaluation.analytics.tabHealth', 'Health');
  }
}

const rootSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, minWidth: 0 };
const textSx: SxProps<Theme> = { color: 'role.text' };

function Notice({ children, testId }: { readonly children: string; readonly testId: string }): ReactNode {
  return (
    <Typography component="output" variant="bodyMedium" sx={textSx} data-testid={testId}>
      {children}
    </Typography>
  );
}

function TabBody({ tab, run, analytics }: { readonly tab: RunAnalyticsTab; readonly run: EvalRun; readonly analytics: AnalyticsEvaluationRun }): ReactNode {
  const isAgentRun = run.execution_mode === 'runtime_plane';
  if (tab === 'tools') return <ToolsTab analytics={analytics} isAgentRun={isAgentRun} />;
  // The model calls need the request log; the recorded steps do not.
  const gap = gapText(analytics, undefined);
  const notice = gap === undefined ? null : <Notice testId="run-analytics-gap">{gap}</Notice>;
  if (tab === 'health') {
    return (
      <>
        {notice}
        <HealthTab analytics={analytics} isAgentRun={isAgentRun} />
      </>
    );
  }
  if (analytics.totals === undefined) return notice;
  const UsageTab = tab === 'costs' ? CostsTab : TokensTab;
  return <UsageTab analytics={analytics} totals={analytics.totals} />;
}

function AnalyticsBody({ projectId, run, tab }: { readonly projectId: string | undefined; readonly run: EvalRun; readonly tab: RunAnalyticsTab }): ReactNode {
  const query = useRunAnalytics(projectId, run.id, true);
  const gap = gapText(undefined, gapOf(query.error));
  if (gap !== undefined) return <Notice testId="run-analytics-gap">{gap}</Notice>;
  if (query.isError) {
    return (
      <Typography role="alert" variant="bodyMedium" sx={textSx}>
        {t('features.agentEvaluation.analytics.loadFailed', 'Failed to load the analytics of this run.')}
      </Typography>
    );
  }
  if (query.data === undefined) {
    return <CircularProgress aria-label={t('features.agentEvaluation.analytics.loading', 'Loading the run analytics')} />;
  }
  return (
    <>
      {!isRunTerminal(run.status) && (
        <Notice testId="run-analytics-partial">
          {t('features.agentEvaluation.analytics.partialRun', 'The run has not finished, so these figures are not complete.')}
        </Notice>
      )}
      <TabBody tab={tab} run={run} analytics={query.data} />
    </>
  );
}

export interface RunAnalyticsViewProps {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  readonly runId: string | undefined;
  /** The agent's versions, to name the one the run scored. */
  readonly versions: readonly VersionName[] | undefined;
  /** The open tab, as the address has it. */
  readonly tab: string | undefined;
  readonly onTabChange: (tab: string) => void;
}

export function RunAnalyticsView({ projectId, applicationId, runId, versions, tab, onTabChange }: RunAnalyticsViewProps): ReactNode {
  const permissions = useEvaluationPermissions(projectId);
  const runQuery = useEvalRun(projectId, runId);
  const datasets = useEvalDatasets(permissions.canReadDatasets ? projectId : undefined, applicationId);
  const suites = useEvalSuites(permissions.canReadRuns ? projectId : undefined);
  const run = runQuery.data;
  const active = tabOf(tab);

  // The address names the agent too: a run of another agent is not on its page.
  const isOtherAgent = isRunOfOtherAgent(run?.application_id, applicationId);

  if (runQuery.isError || isOtherAgent) {
    return (
      <Typography role="alert" variant="bodyMedium" sx={textSx} data-testid="run-analytics-no-run">
        {t('features.agentEvaluation.analytics.noRun', 'This run does not exist, or you do not have permission to view it.')}
      </Typography>
    );
  }
  if (run === undefined) {
    return <CircularProgress aria-label={t('features.agentEvaluation.analytics.loading', 'Loading the run analytics')} />;
  }
  return (
    <Box sx={rootSx} data-testid="run-analytics">
      <Typography variant="bodyMedium" sx={textSx} data-testid="run-analytics-header">
        <ShortIds text={runTitle(runLabels(run, { datasets: datasets.data, suites: suites.data, versions }))} />
      </Typography>
      <BaseTabs
        value={active}
        onChange={(_event: SyntheticEvent, value: RunAnalyticsTab) => onTabChange(value)}
        aria-label={t('features.agentEvaluation.analytics.tabs', 'Run analytics sections')}
      >
        {RUN_ANALYTICS_TABS.map((value) => (
          <BaseTab key={value} value={value} label={tabLabel(value)} data-testid={`run-analytics-tab-${value}`} />
        ))}
      </BaseTabs>
      <AnalyticsBody projectId={projectId} run={run} tab={active} />
    </Box>
  );
}
