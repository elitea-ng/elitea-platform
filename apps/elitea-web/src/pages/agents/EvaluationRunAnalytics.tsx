/**
 * `/agents/:tab/:agentId/evaluation-runs/:runId` — the Analytics page of one
 * evaluation run (issue 4144). The address holds the run and the open tab, so
 * a reload and a shared link show the same thing.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import { useNavigate, useParams, useSearch } from '@tanstack/react-router';

import { RunAnalyticsView } from '@/features/agent-evaluation';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { PageCrumbFallback, usePageCrumbs } from '@/shared/ui/page-chrome';
import { PageToolbar, pageSx } from '@/widgets/page-header';

import { contentSx } from './EditApplication.styles';
import { applicationDetailDisplayName } from './lib/editApplicationMappers';
import { useEditApplicationData } from './lib/useEditApplicationData';
import { EVALUATION_RUNS_VIEW } from './lib/useEvaluationRunsLink';
import { useSelectedProjectId } from './lib/useSelectedProjectId';
import { wireId } from '@elitea/client-core/ids';

interface RunAnalyticsParams {
  readonly tab?: string;
  readonly agentId?: string;
  readonly runId?: string;
}

export function EvaluationRunAnalytics(): ReactNode {
  const projectId = useSelectedProjectId();
  const { tab = 'latest', agentId = '', runId } = useParams({ strict: false }) as RunAnalyticsParams;
  const search = useSearch({ strict: false }) as { readonly tab?: string };
  const navigate = useNavigate();
  const applicationId = /^\d+$/.test(agentId) ? wireId(agentId) : undefined;
  const { detail, versions } = useEditApplicationData(projectId, applicationId, undefined);
  const title = t('pages.agents.runAnalytics.title', 'Run analytics');

  usePageCrumbs([
    {
      label: detail === undefined ? t('pages.agents.editApplication.title', 'Agent') : applicationDetailDisplayName(detail),
      to: `/agents/${encodeURIComponent(tab)}/${encodeURIComponent(agentId)}`,
    },
    { label: title },
  ]);

  const backToRuns = (): void => {
    void navigate({ to: '/agents/$tab/$agentId', params: { tab, agentId }, search: { evaluation_view: EVALUATION_RUNS_VIEW } });
  };
  // The tab replaces the entry: Back leaves the page, it does not walk through the tabs.
  const changeTab = (next: string): void => {
    void navigate({ to: '.', search: (previous: Record<string, unknown>) => ({ ...previous, tab: next }), replace: true });
  };

  return (
    <Box sx={pageSx}>
      <PageToolbar
        secondaryActions={
          <BaseBtn variant="secondary" onClick={backToRuns} data-testid="run-analytics-back">
            {t('pages.agents.runAnalytics.back', 'Back to runs')}
          </BaseBtn>
        }
      />
      <Box sx={contentSx}>
        <PageCrumbFallback title={title} />
        <RunAnalyticsView
          projectId={projectId}
          applicationId={applicationId}
          runId={runId}
          versions={versions}
          tab={search.tab}
          onTabChange={changeTab}
        />
      </Box>
    </Box>
  );
}
