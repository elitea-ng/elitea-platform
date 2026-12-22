/**
 * How the editor's Evaluation tab and the Analytics page of a run reach each
 * other (issue 4144). The page has its own address; the editor remembers in
 * ITS address that Runs was open, so Back and a reload land there again.
 */
import { useNavigate, useSearch } from '@tanstack/react-router';

/** The `evaluation_view` value that opens the editor on Evaluation, Runs. */
export const EVALUATION_RUNS_VIEW = 'runs';

export interface EvaluationRunsLink {
  readonly startOnRuns: boolean;
  readonly onOpenAnalytics: (runId: string) => void;
}

export function useEvaluationRunsLink(tab: string | undefined, agentId: string | undefined): EvaluationRunsLink {
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { readonly evaluation_view?: string };
  const openAnalytics = async (runId: string): Promise<void> => {
    // Replace first: the entry that Back returns to must say that Runs was open.
    await navigate({
      to: '.',
      search: (previous: Record<string, unknown>) => ({ ...previous, evaluation_view: EVALUATION_RUNS_VIEW }),
      replace: true,
    });
    await navigate({
      to: '/agents/$tab/$agentId/evaluation-runs/$runId',
      params: { tab: tab ?? 'latest', agentId: agentId ?? '', runId },
    });
  };
  return {
    startOnRuns: search.evaluation_view === EVALUATION_RUNS_VIEW,
    onOpenAnalytics: (runId) => void openAnalytics(runId),
  };
}
