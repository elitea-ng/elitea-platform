/**
 * The reads behind a run's Excel file, over the generated client.
 *
 * They are the scorecard's and the Analytics page's own reads, so the file has
 * no data that those two do not show the same person.
 */
import { getEvalScorecard } from '@/shared/api/generated/applications/applications';
import type { AnalyticsEvaluationRun, EvalScorecard } from '@/shared/api/generated/model';

import { gapOf, gapText } from '../lib/analyticsGap';
import { fetchRunAnalytics } from './evaluationInsightsApi';

/** The server's largest scorecard page, and so the most results one file holds. */
const EXPORT_MAX_RESULTS = 2000;

export async function fetchExportScorecard(projectId: string, runId: string): Promise<EvalScorecard> {
  const envelope: unknown = await getEvalScorecard(projectId, runId, { limit: EXPORT_MAX_RESULTS, offset: 0 });
  return (envelope as { readonly data: EvalScorecard }).data;
}

export interface ExportUsage {
  readonly analytics: AnalyticsEvaluationRun | undefined;
  /** Why the file has no usage, or only a part of it. */
  readonly note: string | undefined;
}

/** The usage of a run, or the reason there is none. Any other failure is a failed export. */
export async function fetchExportUsage(projectId: string, runId: string, allowed: boolean): Promise<ExportUsage> {
  if (!allowed) return { analytics: undefined, note: gapText(undefined, 'forbidden') };
  try {
    const analytics = await fetchRunAnalytics(projectId, runId);
    return { analytics, note: gapText(analytics, undefined) };
  } catch (error) {
    const gap = gapOf(error);
    if (gap === undefined) throw error;
    return { analytics: undefined, note: gapText(undefined, gap) };
  }
}
