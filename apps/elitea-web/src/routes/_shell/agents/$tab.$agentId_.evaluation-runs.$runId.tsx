/**
 * `/agents/:tab/:agentId/evaluation-runs/:runId` -> the Analytics page of one
 * evaluation run (issue 4144). `$agentId_` un-nests it: the page takes the
 * place of the agent editor, which would otherwise stay mounted around it.
 */
import { createFileRoute } from '@tanstack/react-router';

import { EvaluationRunAnalytics } from '@/pages/agents/EvaluationRunAnalytics';

import { RouteError, RoutePending } from '../../-ui/RouteStatus';
import { pickParams } from '../../-search/params';

export const Route = createFileRoute('/_shell/agents/$tab/$agentId_/evaluation-runs/$runId')({
  validateSearch: pickParams('tab'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: EvaluationRunAnalytics,
});
