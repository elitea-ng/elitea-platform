/**
 * The counts and the top lists of the Security signals overview (ADR-0058
 * decision 9, E5.3, issue 2405): the open high-severity signals, the
 * signals of the range by severity, and the top projects, agents and
 * sources. Counts only, as the route answers them: no subject is named.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { SecuritySignalAggregates } from './api/adminSecuritySignalsApi';
import { SIGNAL_SEVERITIES, severityTotals, signalTotal } from './securityOverviewModel';
import { SecurityPanel } from './SecurityPanel';
import type { ProjectId } from '@elitea/client-core/ids';

function severityLabel(severity: string): string {
  switch (severity) {
    case 'critical':
      return t('pages.admin.securitySignals.severity.critical', 'Critical');
    case 'high':
      return t('pages.admin.securitySignals.severity.high', 'High');
    case 'medium':
      return t('pages.admin.securitySignals.severity.medium', 'Medium');
    case 'low':
      return t('pages.admin.securitySignals.severity.low', 'Low');
    default:
      return t('pages.admin.securitySignals.severity.info', 'Info');
  }
}

function Stat({ label, value, testId }: { readonly label: string; readonly value: number; readonly testId: string }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: '6rem' }} data-testid={testId} data-count={value}>
      <Typography variant="bodySmall" component="span" sx={{ color: 'role.textMuted' }}>
        {label}
      </Typography>
      <Typography variant="headingMedium" component="span">
        {value}
      </Typography>
    </Box>
  );
}

/** The headline counts: open high-severity signals first, then every signal, then each severity. */
export function SecurityCounts({ aggregates }: { readonly aggregates: SecuritySignalAggregates }): ReactNode {
  const bySeverity = severityTotals(aggregates);
  return (
    <SecurityPanel title={t('pages.admin.securitySignals.counts.title', 'Last 24 hours')} testId="security-counts">
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 3 }}>
        <Stat
          label={t('pages.admin.securitySignals.counts.openHigh', 'Open high-severity')}
          value={aggregates.open_high_severity}
          testId="security-count-open-high"
        />
        <Stat label={t('pages.admin.securitySignals.counts.total', 'All signals')} value={signalTotal(aggregates)} testId="security-count-total" />
        {SIGNAL_SEVERITIES.map((severity) => (
          <Stat key={severity} label={severityLabel(severity)} value={bySeverity[severity] ?? 0} testId={`security-count-${severity}`} />
        ))}
      </Box>
    </SecurityPanel>
  );
}

interface TopRow {
  readonly key: string;
  readonly label: string;
  readonly count: number;
}

function TopList({ title, rows, testId }: { readonly title: string; readonly rows: readonly TopRow[]; readonly testId: string }): ReactNode {
  return (
    <SecurityPanel title={title} testId={testId}>
      {rows.length === 0 ? (
        <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
          {t('pages.admin.securitySignals.top.empty', 'None in this range.')}
        </Typography>
      ) : (
        <Box component="ol" sx={{ m: 0, p: 0, listStyle: 'none', display: 'flex', flexDirection: 'column', gap: 0.5 }}>
          {rows.map((row) => (
            <Box component="li" key={row.key} sx={{ display: 'flex', justifyContent: 'space-between', gap: 2 }}>
              <Typography variant="bodySmall" component="span" sx={{ color: 'role.text' }}>
                {row.label}
              </Typography>
              <Typography variant="bodySmall" component="span" sx={{ color: 'role.text', fontVariantNumeric: 'tabular-nums' }}>
                {row.count}
              </Typography>
            </Box>
          ))}
        </Box>
      )}
    </SecurityPanel>
  );
}

function projectLabel(projectId: ProjectId | null): string {
  return projectId === null
    ? t('pages.admin.securitySignals.top.platform', 'Platform')
    : t('pages.admin.securitySignals.top.project', 'Project {{id}}', { id: projectId });
}

/** The top projects, agents and sources, each as the route ranks them. */
export function SecurityTopLists({ aggregates }: { readonly aggregates: SecuritySignalAggregates }): ReactNode {
  return (
    <Box sx={{ display: 'grid', gap: 2, gridTemplateColumns: 'repeat(auto-fit, minmax(14rem, 1fr))' }}>
      <TopList
        title={t('pages.admin.securitySignals.top.projects', 'Top projects')}
        testId="security-top-projects"
        rows={aggregates.top_projects.map((row) => ({ key: row.project_id ?? 'platform', label: projectLabel(row.project_id), count: row.count }))}
      />
      <TopList
        title={t('pages.admin.securitySignals.top.agents', 'Top agents')}
        testId="security-top-agents"
        rows={aggregates.top_agents.map((row) => ({
          key: String(row.agent_id),
          label: t('pages.admin.securitySignals.top.agent', 'Agent {{id}}', { id: row.agent_id }),
          count: row.count,
        }))}
      />
      <TopList
        title={t('pages.admin.securitySignals.top.sources', 'Top sources')}
        testId="security-top-sources"
        rows={aggregates.top_sources.map((row) => ({ key: row.source, label: row.source, count: row.count }))}
      />
    </Box>
  );
}
