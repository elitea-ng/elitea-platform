/**
 * features/notifications/lib/timestamp.ts — port of
 * `apps/elitea-ui/src/common/convertChatConversationMessages.js:21-33`'s
 * `convertTime`, consumed by `NotificationListItem.jsx:105`
 * (`formatDistanceToNow(new Date(convertTime(notification.created_at)))`).
 *
 * Not available from `shared/lib` (chat's C-series units, which own the
 * rest of that source file, have not landed) — duplicated locally as a
 * self-contained ~10-line function rather than reached for across the
 * ownership fence. Flagged for consolidation once a chat unit lands the
 * same helper in `shared/lib`.
 *
 * Normalizes a backend timestamp that may be missing an explicit UTC
 * marker into one `new Date(...)` parses as UTC rather than local time —
 * `"2026-01-01 12:00:00"` (space-separated, naive) becomes
 * `"2026-01-01T12:00:00Z"`; a string already carrying `Z` or a `+offset`
 * is returned unchanged.
 */
import { format } from 'date-fns';

export function normalizeNotificationTimestamp(time: string): string {
  const timeStrings = time.split(' ');
  if (timeStrings.length > 1) {
    return `${timeStrings[0]}T${timeStrings[1]}Z`;
  }
  if (time.at(-1) === 'Z') {
    return time;
  }
  if (time.includes('+')) {
    return time;
  }
  return `${time}Z`;
}

/**
 * The Notifications TABLE's `Date & Time` column:
 * `format(new Date(value), 'dd-MMM-yyyy, kk:mm')`
 * (`NotificationTable.jsx:200-206`). A live deployment renders
 * `12-Jun-2026, 15:55`.
 *
 * `kk`, not `HH`, is deliberate — it is the reference's own pattern, and the
 * two differ: date-fns `kk` is the 1-24 clock, so midnight formats as `24:00`
 * rather than `00:00`. Reproduced rather than "corrected", because the column
 * has to match what production prints.
 *
 * The value goes through `normalizeNotificationTimestamp` first: the list
 * endpoint returns RFC3339, but the single-item endpoints return
 * `2006-01-02T15:04:05` with no zone, which `new Date` reads as LOCAL time
 * and would shift the whole column by the viewer's offset.
 *
 * An unparseable value renders as an empty cell rather than the string
 * `Invalid Date`.
 */
export function formatNotificationTimestamp(value: string | undefined): string {
  if (!value) return '';
  const parsed = new Date(normalizeNotificationTimestamp(value));
  if (Number.isNaN(parsed.getTime())) return '';
  return format(parsed, 'dd-MMM-yyyy, kk:mm');
}

const UNITS: readonly (readonly [Intl.RelativeTimeFormatUnit, number])[] = [
  ['year', 31_536_000],
  ['month', 2_592_000],
  ['day', 86_400],
  ['hour', 3_600],
  ['minute', 60],
];

/** "27 minutes ago" in the language of the app (`locale`), from a stored time. */
export function relativeNotificationTime(value: string, locale: string, now: number = Date.now()): string {
  const time = new Date(normalizeNotificationTimestamp(value)).getTime();
  if (Number.isNaN(time)) return '';
  const seconds = Math.round((time - now) / 1000);
  const formatter = new Intl.RelativeTimeFormat(locale, { numeric: 'auto' });
  for (const [unit, size] of UNITS) {
    if (Math.abs(seconds) >= size) return formatter.format(Math.trunc(seconds / size), unit);
  }
  return formatter.format(Math.min(0, Math.trunc(seconds / 60)), 'minute');
}

export type NotificationDay = 'today' | 'yesterday' | 'week' | 'earlier';

/** The date group a time falls in, by the local calendar day. */
export function notificationDay(value: string, now: Date = new Date()): NotificationDay {
  const time = new Date(normalizeNotificationTimestamp(value));
  if (Number.isNaN(time.getTime())) return 'earlier';
  const startOfDay = (date: Date): number => new Date(date.getFullYear(), date.getMonth(), date.getDate()).getTime();
  const days = Math.round((startOfDay(now) - startOfDay(time)) / 86_400_000);
  if (days <= 0) return 'today';
  if (days === 1) return 'yesterday';
  return days < 7 ? 'week' : 'earlier';
}
