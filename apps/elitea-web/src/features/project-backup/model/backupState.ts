/** The state of a backup or a restore job, as a word and a tone (issue 3920). */
import type { StatusTone } from '@/shared/ui/status-chip';
import { t } from '@/shared/i18n';

export type JobState = 'queued' | 'running' | 'ready' | 'succeeded' | 'partial' | 'failed' | 'canceled' | 'expired';

export function stateLabel(state: JobState): string {
  switch (state) {
    case 'queued':
      return t('projectBackup.state.queued', 'Waiting');
    case 'running':
      return t('projectBackup.state.running', 'Running');
    case 'ready':
      return t('projectBackup.state.ready', 'Ready');
    case 'succeeded':
      return t('projectBackup.state.succeeded', 'Done');
    case 'partial':
      return t('projectBackup.state.partial', 'Done, with failures');
    case 'failed':
      return t('projectBackup.state.failed', 'Failed');
    case 'canceled':
      return t('projectBackup.state.canceled', 'Canceled');
    case 'expired':
      return t('projectBackup.state.expired', 'Expired');
  }
}

export function stateTone(state: JobState): StatusTone {
  switch (state) {
    case 'ready':
    case 'succeeded':
      return 'success';
    case 'partial':
      return 'warning';
    case 'failed':
      return 'danger';
    case 'queued':
    case 'running':
      return 'info';
    case 'canceled':
    case 'expired':
      return 'neutral';
  }
}

/** A job that is still working: its row shows a progress and the page keeps asking. */
export const isActive = (state: JobState): boolean => state === 'queued' || state === 'running';

/** The share of a job that is done, 0 to 100, or undefined when the server has not said how much there is. */
export function percentDone(progress: { readonly done?: number | undefined; readonly total?: number | undefined } | undefined): number | undefined {
  const total = progress?.total;
  const done = progress?.done;
  if (total === undefined || done === undefined || total <= 0) return undefined;
  return Math.min(100, Math.round((done / total) * 100));
}
