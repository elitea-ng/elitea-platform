/** `/pipelines/:tab/:agentId/history` -> the pipeline's Run history page (#3894), as v1's separate `/history` page. */
import { createFileRoute } from '@tanstack/react-router';

import { PipelineRunHistory } from '@/pages/pipelines/PipelineRunHistory';

import { RouteError, RoutePending } from '../../-ui/RouteStatus';

export const Route = createFileRoute('/_shell/pipelines/$tab/$agentId/history')({
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: PipelineRunHistory,
});
