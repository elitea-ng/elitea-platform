import { asRecord, SECURITY_SIGNAL_EVENT } from '@/features/notifications/notificationModel';
import type { InboxRow } from '@/features/notifications/NotificationsView';

/** Equal notifications on one row: they say the same and lead to the same place. Newest first. */
export interface InboxGroup {
  /** The newest one; the row's text, age and target come from it. */
  latest: InboxRow;
  rows: readonly InboxRow[];
}

/** What makes two security signals "the same event" (the web's rule, `lib/group.ts`): the same subject, never the same id. */
const SUBJECT = ['kind', 'signal_type', 'severity', 'scope', 'subject'];

function groupKey(row: InboxRow): string {
  // Other types keep a row each: a mention or an invitation is about one moment.
  if (row.event_type !== SECURITY_SIGNAL_EVENT) return row.id;
  const meta = asRecord(row.meta);
  return JSON.stringify([row.event_type, row.is_seen, ...SUBJECT.map((field) => meta?.[field] ?? null)]);
}

/** Folds equal notifications into one row each. A read group never hides an unread notification. */
export function groupNotifications(rows: readonly InboxRow[]): InboxGroup[] {
  const groups = new Map<string, InboxRow[]>();
  for (const row of rows) {
    const key = groupKey(row);
    const same = groups.get(key);
    if (same) same.push(row);
    else groups.set(key, [row]);
  }
  const at = (row: InboxRow | undefined) => Date.parse(row?.created_at ?? '') || 0;
  return [...groups.values()]
    .map((same) => [...same].sort((a, b) => at(b) - at(a)))
    .sort((a, b) => at(b[0]) - at(a[0]))
    .flatMap((same) => (same[0] ? [{ latest: same[0], rows: same }] : []));
}
