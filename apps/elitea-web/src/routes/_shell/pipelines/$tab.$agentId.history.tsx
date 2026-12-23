/** `/pipelines/:tab/:agentId/history` -> the pipeline's Run history page (#3894), as v1's separate `/history` page. */
import { createFileRoute } from '@tanstack/react-router';

import { PipelineRunHistory } from '@/pages/pipelines/PipelineRunHistory';

import { RouteError, RoutePending } from '../../-ui/RouteStatus';

export const Route = createFileRoute('/_shell/pipelines/$tab/$agentId/history')({
  // The version the editor had open, so closing the page returns to it.
  validateSearch: (search: Record<string, unknown>) => ({
    // A numeric id is parsed to a number by the router's search parser.
    version: typeof search['version'] === 'string' || typeof search['version'] === 'number' ? String(search['version']) : undefined,
  }),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: PipelineRunHistory,
});
