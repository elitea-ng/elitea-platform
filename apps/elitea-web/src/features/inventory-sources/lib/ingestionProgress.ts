/**
 * The words and numbers of a running ingestion's progress row (issue 3924).
 *
 * The engine writes its progress on the source's status row every few
 * seconds: the step, the files done of the files in that step, the files that
 * failed, the files being read now, the model's tokens and an estimate of the
 * time left in the step. These functions turn that object into what the row
 * says. They are pure so the wording is tested once, here.
 */
import type { IngestionStatus } from '@/entities/inventory';
import { t } from '@/shared/i18n';

type IngestionProgress = IngestionStatus['progress'];

const PHASES: Readonly<Record<string, () => string>> = {
  clone: () => t('inventory.progress.phase.clone', 'Cloning the source'),
  select: () => t('inventory.progress.phase.select', 'Selecting files'),
  parse: () => t('inventory.progress.phase.parse', 'Parsing code'),
  extract: () => t('inventory.progress.phase.extract', 'Extracting entities'),
  relations: () => t('inventory.progress.phase.relations', 'Extracting relations'),
  quality: () => t('inventory.progress.phase.quality', 'Checking graph quality'),
  communities: () => t('inventory.progress.phase.communities', 'Detecting communities'),
  labels: () => t('inventory.progress.phase.labels', 'Labelling communities'),
  embeddings: () => t('inventory.progress.phase.embeddings', 'Generating embeddings'),
  commit: () => t('inventory.progress.phase.commit', 'Saving the graph'),
};

/** The step's name; an unknown step is shown as the engine names it. */
function phaseLabel(phase: string): string {
  return PHASES[phase]?.() ?? phase;
}

/** Done of total as a percentage, or null when the step is not counted by file. */
export function progressPercent(progress: IngestionProgress): number | null {
  if (progress === null) return null;
  const { filesDone, filesTotal } = progress;
  if (filesDone === null || filesTotal === null || filesTotal <= 0) return null;
  return Math.min(100, Math.round((filesDone / filesTotal) * 100));
}

/** "about 3 min left in this step", or '' when there is no estimate. */
function etaText(seconds: number | null): string {
  if (seconds === null || seconds <= 0) return '';
  if (seconds < 60) return t('inventory.progress.etaUnderMinute', 'under a minute left in this step');
  const minutes = Math.round(seconds / 60);
  if (minutes < 120) {
    return t('inventory.progress.etaMinutes', 'about {{minutes}} min left in this step', { minutes });
  }
  return t('inventory.progress.etaHours', 'about {{hours}} h left in this step', {
    hours: Math.round(minutes / 60),
  });
}

/** The first line: the step and its files ("Extracting entities · 12 of 40 files, 1 failed"). */
export function progressHeadline(status: IngestionStatus): string {
  const progress = status.progress;
  if (progress === null) {
    return status.message === '' ? t('inventory.progress.starting', 'Starting the ingestion…') : status.message;
  }
  const step = phaseLabel(progress.phase);
  if (progress.filesTotal === null || progress.filesTotal <= 0) return step;
  const files = t('inventory.progress.files', '{{done}} of {{total}} files', {
    done: progress.filesDone ?? 0,
    total: progress.filesTotal,
  });
  const failed =
    progress.filesFailed !== null && progress.filesFailed > 0
      ? t('inventory.progress.failed', ', {{failed}} failed', { failed: progress.filesFailed })
      : '';
  return `${step} · ${files}${failed}`;
}

/**
 * The run's failed files, on the steps that do not count files themselves
 * (the step's own count is in the headline): '' when none failed.
 */
function runFailedText(progress: NonNullable<IngestionProgress>): string {
  const failed = progress.failedFiles ?? 0;
  if (failed <= 0) return '';
  if (progress.filesTotal !== null && progress.filesTotal > 0 && (progress.filesFailed ?? 0) === failed) return '';
  return t('inventory.progress.runFailed', 'Files failed so far: {{count}} (the next run reads them again)', {
    count: failed,
  });
}

/**
 * The second line: tokens and calls, the run's failed files, then the
 * estimate; '' when nothing is known.
 */
export function progressDetails(progress: IngestionProgress): string {
  if (progress === null) return '';
  const parts: string[] = [];
  if (progress.promptTokens !== null && progress.completionTokens !== null && (progress.calls ?? 0) > 0) {
    parts.push(
      t('inventory.progress.tokens', '{{input}} tokens in, {{output}} out ({{calls}} model calls)', {
        input: progress.promptTokens.toLocaleString(),
        output: progress.completionTokens.toLocaleString(),
        calls: progress.calls ?? 0,
      }),
    );
  }
  const failed = runFailedText(progress);
  if (failed !== '') parts.push(failed);
  const eta = etaText(progress.etaSeconds);
  if (eta !== '') parts.push(eta);
  return parts.join(' · ');
}

/** "Reading src/a.py and 2 more", or '' when no file is being read. */
export function currentFilesText(progress: IngestionProgress): string {
  const files = progress?.currentFiles ?? [];
  const head = files[0];
  if (head === undefined) return '';
  if (files.length === 1) return t('inventory.progress.reading', 'Reading {{file}}', { file: head });
  return t('inventory.progress.readingMore', 'Reading {{file}} and {{more}} more', {
    file: head,
    more: files.length - 1,
  });
}
