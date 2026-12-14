/**
 * The security signals the e2e stack's ledger holds for the Signals journeys
 * (issue 3640).
 *
 * The stack's elitea-main reads a test-only signal key that platform-material
 * generates at stack start (`deploy/docker-compose.e2e-standalone.yml`), so
 * its ledger accepts signals. `auth.setup.ts` seeds a few through the real
 * request path, never with SQL: the member persona holds no administration
 * permission, so each read below is refused by the central administration
 * gate, and each refusal is one `access.authz_denied` (the access signal
 * sink, the request-path buffer, ingest). Repeated refusals of one caller may
 * coalesce into one row; the journeys need one.
 */
import { expect, type APIRequestContext } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';

/** The type of the seeded signals. */
export const SEEDED_SIGNAL_TYPE = 'access.authz_denied';

/** The administration reads the member persona is refused. */
const REFUSED_READS = [
  '/api/v2/admin/security_signals',
  '/api/v2/admin/security_signals/aggregates',
  '/api/v2/admin/security_signals/posture',
] as const;

/**
 * Seeds the signals with the member persona's signed-in request context.
 * Best effort: the persona's sign-in, which every journey depends on, never
 * fails on it. A seed that recorded nothing fails only the Signals journeys
 * (`seededSignalId`), with the statuses logged here.
 */
export async function seedSecuritySignals(request: APIRequestContext): Promise<void> {
  for (const route of REFUSED_READS) {
    const answer = await request.get(`${BASE_URL}${route}`).catch(() => undefined);
    if (answer?.status() !== 403) {
      // eslint-disable-next-line no-console -- the cause next to the Signals journeys' failure, never a setup failure
      console.warn(
        `security signal seed: ${route} answered ${answer?.status() ?? 'no response'} for the member persona, not 403`,
      );
    }
  }
}

/**
 * The id of the newest seeded signal, read from the real list route with an
 * administrator's request context. Ingest is asynchronous (the request-path
 * buffer), so it waits for the row.
 */
export async function seededSignalId(request: APIRequestContext): Promise<string> {
  let id = '';
  await expect
    .poll(
      async () => {
        const answer = await request.get(`${BASE_URL}/api/v2/admin/security_signals`, {
          params: { type: SEEDED_SIGNAL_TYPE, limit: 1 },
        });
        if (answer.status() !== 200) return '';
        const body = (await answer.json()) as { readonly signals: readonly { readonly signal_id: string }[] };
        id = body.signals[0]?.signal_id ?? '';
        return id;
      },
      {
        message: 'the seeded access.authz_denied signal is in the ledger (see the setup log for the seed statuses)',
        timeout: 30_000,
      },
    )
    .not.toBe('');
  return id;
}

interface NotificationPage {
  readonly data?: { readonly rows?: readonly { readonly event_type: string; readonly is_seen: boolean }[] };
}

/** How long the seed waits for the notification dispatcher (a pass every 5 s). */
const NOTIFICATION_WAIT_MS = 30_000;

/**
 * Marks read the bell notifications the seeded signals give the
 * administrator (the default notification route notifies every holder of
 * `security.signals.view`), with the administrator's signed-in request
 * context, so the seed changes no other journey or screenshot: the shell's
 * bell shows no unread dot it did not show before. It waits for the signal
 * and then for the dispatcher's notification, then marks every notification
 * of the administrator seen through the real route. Best effort, as the
 * seed: a notification that never comes leaves nothing to mark.
 *
 * The route is the bell's own: the administrator's PERSONAL project
 * (`NotificationButton` reads `personal_project_id`), never the seeded
 * project 1. Notifications are the caller's whatever the project, but the
 * route resolves its permission in the project it names, and project 1's
 * per-project roles (`scripts/e2e-stack.sh seed`) grant only
 * `models.notifications.notifications.list`, so a mark-read there answers
 * 403. In the personal project the central `admin` role's grants apply,
 * which include `models.notifications.notification.update` (shared 0079).
 */
export async function settleSeededNotifications(request: APIRequestContext): Promise<void> {
  // No signal (a seed that recorded nothing) is the Signals journeys'
  // failure to report, not this one's.
  await seededSignalId(request).catch(() => undefined);
  const projectId = await personalProjectId(request);
  if (!projectId) {
    // eslint-disable-next-line no-console -- the cause next to a visual diff of the bell, never a setup failure
    console.warn("security signal seed: the administrator's personal project is unknown, notifications left unread");
    return;
  }
  const list = `${BASE_URL}/api/v2/notifications/notifications/prompt_lib/${projectId}`;
  const deadline = Date.now() + NOTIFICATION_WAIT_MS;
  while (Date.now() < deadline) {
    const answer = await request.get(list, { params: { only_new: true, limit: 50, offset: 0 } }).catch(() => undefined);
    const body = answer?.ok() ? ((await answer.json()) as NotificationPage) : undefined;
    if (body?.data?.rows?.some((row) => row.event_type === 'security_signal' && !row.is_seen)) break;
    await new Promise((resolve) => setTimeout(resolve, 1_000));
  }
  const marked = await request.put(list, { data: { ids: 'all', is_seen: true } }).catch(() => undefined);
  if (!marked?.ok()) {
    const body = marked ? await marked.text().catch(() => '') : '';
    // eslint-disable-next-line no-console -- the cause next to a visual diff of the bell, never a setup failure
    console.warn(
      `security signal seed: marking the administrator's notifications read answered ${marked?.status() ?? 'no response'}: ${body.slice(0, 500)}`,
    );
  }
}

/** The caller's personal project, as the bell reads it (`GET /social/author`). */
async function personalProjectId(request: APIRequestContext): Promise<string | undefined> {
  const answer = await request.get(`${BASE_URL}/api/v2/social/author/`).catch(() => undefined);
  if (!answer?.ok()) return undefined;
  const id = ((await answer.json()) as { personal_project_id?: string | number | null }).personal_project_id;
  return id === undefined || id === null || id === '' ? undefined : String(id);
}
