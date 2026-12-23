/** Export to Excel of one run (issue 4144). */
import { useMutation } from '@tanstack/react-query';

import type { EvalRun } from '@/shared/api/generated/model';
import { triggerBlobDownload } from '@/shared/lib/download';

import { fetchExportScorecard, fetchExportUsage } from '../api/runExportApi';
import { runLabels, type RunNames } from '../lib/runLabels';
import { runWorkbook, workbookSize } from '../lib/runWorkbook';

/** The most text one file holds. A browser builds the file in memory, so it has a limit. */
const EXPORT_MAX_CHARACTERS = 20_000_000;

/** The run is larger than one file may be. Nothing is downloaded: a cut file looks like a complete one. */
export class RunTooLargeError extends Error {}

interface ExportArgs {
  readonly projectId: string;
  readonly run: EvalRun;
  readonly names: RunNames;
  readonly canViewAnalytics: boolean;
}

async function exportRun({ projectId, run, names, canViewAnalytics }: ExportArgs): Promise<void> {
  const [scorecard, usage] = await Promise.all([
    fetchExportScorecard(projectId, run.id),
    fetchExportUsage(projectId, run.id, canViewAnalytics),
  ]);
  if (scorecard.total > scorecard.results.length) throw new RunTooLargeError();
  const sheets = runWorkbook({ scorecard, labels: runLabels(scorecard.run, names), analytics: usage.analytics, usageNote: usage.note });
  if (workbookSize(sheets) > EXPORT_MAX_CHARACTERS) throw new RunTooLargeError();
  // Loaded on demand: most visits to the page export nothing.
  const { guardedWorkbookBlob } = await import('@/shared/lib/xlsx');
  triggerBlobDownload(await guardedWorkbookBlob(sheets), `evaluation-run-${run.id}.xlsx`);
}

export function useRunExport() {
  return useMutation({ mutationFn: exportRun });
}
