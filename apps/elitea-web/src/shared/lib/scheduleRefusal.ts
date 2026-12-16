/**
 * The message of a refused pipeline schedule save (issue 3782). The server
 * answers 400 with `{error, code}` for a cron that would run more often than
 * every 5 minutes, an unknown time zone, or a cron that names its own zone;
 * the settings tab shows a sentence of its own for each, in the person's
 * language, and the server's text for any other refusal.
 */
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

/** The message for a refused schedule save, or undefined when `error` is not one the schedule route answers. */
export function scheduleRefusalMessage(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http' || error.failure.status !== 400) return undefined;
  const body = error.failure.body;
  const code = isRecord(body) ? body['code'] : undefined;
  switch (code) {
    case 'schedule_too_frequent':
      return t(
        'shared.lib.scheduleRefusal.tooFrequent',
        'This schedule would run more often than every 5 minutes. Choose a schedule whose runs are at least 5 minutes apart.',
      );
    case 'schedule_timezone_invalid':
      return t('shared.lib.scheduleRefusal.timezone', 'This time zone is not known. Pick one from the list, such as Europe/Berlin.');
    case 'schedule_cron_timezone_prefix':
      return t(
        'shared.lib.scheduleRefusal.cronZonePrefix',
        'Remove CRON_TZ= from the expression and choose the time zone in the time zone field.',
      );
    default:
      return undefined;
  }
}
