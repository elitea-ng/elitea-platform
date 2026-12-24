import { originOf } from '@/api/paths';
import { NotificationFrameSchema, notificationScope } from '@/api/queries/notifications';
import type { SseEvent } from '@elitea/client-core/stream';
import { ResumableStream, type ResumableStreamOptions } from '@/api/sse/stream';
import { projectScope } from '@/lib/abortRegistry';
import { type ObjectId, isObjectId } from '@/api/ids';

export const NOTIFICATION_EVENTS = {
  ready: 'notifications_ready',
  notify: 'notifications_notify',
} as const;

export function notificationsStreamUrl(origin: string, projectId: ObjectId): string | null {
  const base = originOf(origin);
  if (base === null || !isObjectId(projectId)) return null;
  return `${base}/api/v2/notifications/events/prompt_lib/${projectId}`;
}

/**
 * Handles one notifications frame. Returns true when it announces a
 * notification for `projectId`, or a platform notification, which belongs to
 * no project and so to every project's bell (the caller refreshes the bell).
 */
export function isNotificationForProject(event: SseEvent, projectId: ObjectId): boolean {
  if (event.event !== NOTIFICATION_EVENTS.notify) return false;
  let data: unknown;
  try {
    data = JSON.parse(event.data);
  } catch {
    return false;
  }
  const parsed = NotificationFrameSchema.safeParse(data);
  return parsed.success && (parsed.data.project_id === projectId || notificationScope(parsed.data) === 'platform');
}

/**
 * The project's notifications stream. Without a cursor the server starts at
 * its high-water mark (`notifications_ready`), so only new notifications
 * arrive; the cursor then follows every id like any other stream.
 */
export function openNotificationsStream(
  origin: string,
  projectId: ObjectId,
  onNotification: () => void,
  overrides: Partial<ResumableStreamOptions> = {},
): ResumableStream | null {
  const url = notificationsStreamUrl(origin, projectId);
  if (url === null) return null;
  const stream = new ResumableStream({
    url,
    scope: projectScope(projectId),
    onEvent: (event) => {
      if (isNotificationForProject(event, projectId)) onNotification();
    },
    ...overrides,
  });
  void stream.start();
  return stream;
}
