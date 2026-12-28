import type { ProjectId } from '@elitea/client-core/ids';

import { groupNotifications } from '../lib/group';
import type { NotificationGroup } from '../lib/group';
import { normalizeNotificationList } from './normalize';
import { listNotifications } from './notifications';

/** The most rows one list request may ask for (the server's cap). */
const SWEEP_LIMIT = 1000;

/**
 * The ids to send when a group is marked read. The group holds only the rows
 * the list has loaded; older equal rows (one installation had 73 of one audit
 * chain signal for one person) may sit beyond them. One search on the message
 * text, unread only, finds them without paging: rows that fall into the same
 * group are added. A failed search sends what the group already holds.
 */
export async function idsToMarkRead(projectId: ProjectId, group: NotificationGroup): Promise<readonly string[]> {
  const message = group.latest.meta?.message;
  if (group.isSeen || typeof message !== 'string' || message.trim() === '') return group.ids;
  try {
    const page = await listNotifications({ projectId, pageSize: SWEEP_LIMIT, params: { only_new: true }, search: message });
    const same = groupNotifications(normalizeNotificationList(page.rows)).find((candidate) => candidate.key === group.key);
    return same === undefined ? group.ids : [...new Set([...group.ids, ...same.ids])];
  } catch {
    return group.ids;
  }
}
