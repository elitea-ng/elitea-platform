/** The names a run is known by: its date, its suite, its dataset and the agent version it scored. */
import type { EvalDataset, EvalRun, EvalSuite } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

/** A version of the agent, as the editor lists them. */
export interface VersionName {
  readonly id: string | number;
  readonly name: string;
}

export interface RunNames {
  readonly datasets: readonly EvalDataset[] | undefined;
  readonly suites: readonly EvalSuite[] | undefined;
  readonly versions: readonly VersionName[] | undefined;
}

export interface RunLabels {
  readonly date: string;
  /** Absent for a run that was started without a suite. */
  readonly suite: string | undefined;
  readonly dataset: string;
  readonly version: string;
}

function nameOf(rows: readonly { readonly id: string | number; readonly name: string }[] | undefined, id: string): string {
  // A deleted or unreadable row still has its number.
  return rows?.find((row) => String(row.id) === id)?.name ?? `#${id}`;
}

export function runLabels(run: EvalRun, names: RunNames): RunLabels {
  const started = run.started_at ?? run.created_at;
  const suiteId = run.snapshot?.suite_id ?? '';
  const versionId = run.application_version_id;
  return {
    date:
      started === undefined || started === ''
        ? `#${run.id}`
        : new Date(started).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' }),
    suite: suiteId === '' ? undefined : nameOf(names.suites, suiteId),
    dataset: nameOf(names.datasets, run.dataset_id),
    version: versionId === null || versionId === undefined ? t('features.agentEvaluation.labels.noVersion', 'unknown') : nameOf(names.versions, String(versionId)),
  };
}

/** The header line of a run: "Run: … · Suite: … · Dataset: … · Version: …". */
export function runTitle(labels: RunLabels): string {
  return [
    t('features.agentEvaluation.labels.run', 'Run: {{value}}', { value: labels.date }),
    ...(labels.suite === undefined ? [] : [t('features.agentEvaluation.labels.suite', 'Suite: {{value}}', { value: labels.suite })]),
    t('features.agentEvaluation.labels.dataset', 'Dataset: {{value}}', { value: labels.dataset }),
    t('features.agentEvaluation.labels.version', 'Version: {{value}}', { value: labels.version }),
  ].join(' · ');
}
