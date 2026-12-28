import { parseObjectId, type ProjectId } from '@elitea/client-core/ids';
/**
 * The web push service worker (ADR-0045 decision 6, U3 contract §4).
 *
 * `push-sw.ts` installs this on the worker's `self`; the `elitea-push-worker`
 * Vite plugin (vite.config.ts) bundles that entry into one classic script,
 * `push-sw.js`, at the app's base path (`/app/push-sw.js`), so its scope is
 * the whole app. The app registers it only when the person turns on "Web push
 * in this browser" (Settings › Notifications) and removes it when they turn
 * that off (`features/notifications/lib/webPush.ts`).
 *
 * The payload is content-free: a type, ids and an outcome. The notice text is
 * fixed here and nothing is fetched to fill it. The text is English: a worker
 * cannot read the app's catalogue.
 *
 * A security signal push (ADR-0058 E5.8) has no type: exactly a `title`, a
 * `severity` and a relative `link` to the person's notifications. The title
 * is shown only when it is one of the server's fixed titles, and the link is
 * followed only when it is that page, so a payload cannot put text in a
 * notice or send a click anywhere else.
 *
 * Self-contained on purpose: it imports nothing at runtime, so the bundle is
 * this file and nothing of the app. The product name for a notice that names
 * no run comes in from `push-sw.ts`, which reads it from the build's default
 * pack (ADR-0052 W3.4): the worker cannot read the served pack. `PushWorkerScope` is the part of
 * `ServiceWorkerGlobalScope` it uses, so the tests drive it with a fake.
 */

interface PushPayload {
  readonly type?: string;
  readonly title?: string;
  readonly severity?: string;
  readonly link?: string;
  readonly notification_id?: string;
  readonly project_id?: ProjectId;
  readonly conversation_uuid?: string;
  readonly outcome?: string;
}

interface NoticeText {
  readonly title: string;
  readonly body: string;
}

interface WindowClientLike {
  readonly url: string;
  readonly focused: boolean;
  focus(): Promise<WindowClientLike | null>;
  navigate(url: string): Promise<unknown>;
}

interface SubscriptionLike {
  readonly endpoint: string;
  readonly options: PushSubscriptionOptionsInit;
  toJSON(): { readonly keys?: Record<string, string> };
}

interface ExtendableEventLike {
  waitUntil(work: Promise<unknown>): void;
}

interface PushEventLike extends ExtendableEventLike {
  readonly data: { json(): unknown } | null;
}

interface NotificationEventLike extends ExtendableEventLike {
  readonly notification: { readonly data?: { readonly url?: string } | null; close(): void };
}

interface SubscriptionChangeEventLike extends ExtendableEventLike {
  readonly oldSubscription?: SubscriptionLike | null;
  readonly newSubscription?: SubscriptionLike | null;
}

interface PushWorkerEvents {
  install: ExtendableEventLike;
  activate: ExtendableEventLike;
  push: PushEventLike;
  notificationclick: NotificationEventLike;
  pushsubscriptionchange: SubscriptionChangeEventLike;
}

export interface PushWorkerScope {
  readonly location: { readonly href: string };
  addEventListener<K extends keyof PushWorkerEvents>(type: K, listener: (event: PushWorkerEvents[K]) => void): void;
  skipWaiting(): Promise<void> | void;
  fetch(url: string, init: RequestInit): Promise<unknown>;
  readonly clients: {
    matchAll(options: { type: 'window'; includeUncontrolled: boolean }): Promise<readonly WindowClientLike[]>;
    openWindow(url: string): Promise<unknown>;
    claim(): Promise<void>;
  };
  readonly registration: {
    readonly scope: string;
    showNotification(title: string, options: { body: string; tag: string; data: { url: string } }): Promise<void>;
    readonly pushManager: { subscribe(options: PushSubscriptionOptionsInit): Promise<SubscriptionLike> };
  };
}

const TEXT = {
  completed: { title: 'Run finished', body: 'A run is done.' },
  failed: { title: 'Run failed', body: 'A run stopped with an error.' },
  refused: { title: 'Run refused', body: 'A run was refused by policy or permissions.' },
  waiting: { title: 'Run needs you', body: 'A run waits for your answer.' },
  limit_reached: { title: 'Run stopped at its limit', body: 'A run reached its chain limit.' },
} as const satisfies Record<string, NoticeText>;

/** The only titles a security signal push shows: the server's fixed set (`webpush.securitySignalTitles`). */
const SECURITY_SIGNAL_TITLES: ReadonlySet<string> = new Set([
  'Critical security signal',
  'High security signal',
  'Medium security signal',
  'Security signal',
]);
const SECURITY_SIGNAL_BODY = 'Open your notifications to see it.';
/**
 * `/notifications?notification=<id>`, or the old `/settings/notifications?...`
 * a server that has not changed yet still sends (it redirects): the only
 * pages a security signal push opens.
 */
const SECURITY_SIGNAL_LINK = /^\/(?:settings\/)?notifications\?notification=[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

function isSecuritySignal(payload: PushPayload): boolean {
  return payload.type === undefined && typeof payload.severity === 'string' && typeof payload.title === 'string';
}

/** The relative link of a security signal push when it is the one page it may open. */
function securitySignalLink(payload: PushPayload): string | undefined {
  return typeof payload.link === 'string' && SECURITY_SIGNAL_LINK.test(payload.link) ? payload.link : undefined;
}

// Shown for a payload this worker cannot read or does not know (a newer
// server's type): the subscription is userVisibleOnly, and a push that shows
// nothing makes the browser show its own notice and can cost the subscription.
// Titled with the product's name.
const FALLBACK_BODY = 'There is new activity.';

function readPayload(event: PushEventLike): PushPayload {
  try {
    const value = event.data?.json();
    return typeof value === 'object' && value !== null ? value : {};
  } catch {
    return {};
  }
}

function noticeText(payload: PushPayload, product: string): NoticeText {
  if (isSecuritySignal(payload)) {
    const title = payload.title !== undefined && SECURITY_SIGNAL_TITLES.has(payload.title) ? payload.title : 'Security signal';
    return { title, body: SECURITY_SIGNAL_BODY };
  }
  if (payload.type === 'agent_approval_required') return TEXT.waiting;
  if (payload.type === 'run_finished') {
    return typeof payload.outcome === 'string' && Object.hasOwn(TEXT, payload.outcome)
      ? TEXT[payload.outcome as keyof typeof TEXT]
      : TEXT.completed;
  }
  return { title: product, body: FALLBACK_BODY };
}

function present(value: string | undefined): value is string {
  return value !== undefined && value !== '';
}

/** One notice per security signal notification; a payload of no known shape shares one tag. */
function securityTag(payload: PushPayload): string {
  if (!isSecuritySignal(payload)) return 'activity';
  const link = securitySignalLink(payload);
  return link === undefined ? 'security-signal' : `security-signal-${link.slice(link.indexOf('=') + 1)}`;
}

// `/<project>/chat/<uuid>`, the address of a chat (`shared/lib/chatAddress.ts`), which selects the project itself.
function targetUrl(scope: string, payload: PushPayload): string {
  if (isSecuritySignal(payload)) return `${scope}${(securitySignalLink(payload) ?? '/notifications').slice(1)}`;
  // A push from an older server may carry a project number: it names no project now, so it opens no chat.
  const project = parseObjectId(payload.project_id);
  if (project === null || !present(payload.conversation_uuid)) return scope;
  return `${scope}${encodeURIComponent(project)}/chat/${encodeURIComponent(payload.conversation_uuid)}`;
}

function showsConversation(clientUrl: string, conversationUuid: string | undefined): boolean {
  if (!present(conversationUuid)) return false;
  try {
    const url = new URL(clientUrl);
    return url.pathname.endsWith(`/chat/${conversationUuid}`) || url.searchParams.get('conversation') === conversationUuid;
  } catch {
    return false;
  }
}

function subscriptionBody(subscription: SubscriptionLike): { endpoint: string; keys: { p256dh: string; auth: string } } {
  const keys = subscription.toJSON().keys ?? {};
  return { endpoint: subscription.endpoint, keys: { p256dh: keys['p256dh'] ?? '', auth: keys['auth'] ?? '' } };
}

/**
 * @param product the product's name (the default pack's `product.shortName`),
 *   the title of a notice that names no run.
 */
export function installPushWorker(sw: PushWorkerScope, product: string): void {
  const windowClients = (): Promise<readonly WindowClientLike[]> => sw.clients.matchAll({ type: 'window', includeUncontrolled: true });

  async function onPush(payload: PushPayload): Promise<void> {
    const text = noticeText(payload, product);
    const clients = await windowClients();
    if (clients.some((client) => client.focused && showsConversation(client.url, payload.conversation_uuid))) return;
    const id = present(payload.notification_id) ? payload.notification_id : present(payload.type) ? payload.type : securityTag(payload);
    await sw.registration.showNotification(text.title, {
      body: text.body,
      tag: `elitea-${id}`,
      data: { url: targetUrl(sw.registration.scope, payload) },
    });
  }

  async function onClick(event: NotificationEventLike): Promise<unknown> {
    event.notification.close();
    const scope = sw.registration.scope;
    const url = event.notification.data?.url ?? scope;
    const app = (await windowClients()).find((client) => client.url.startsWith(scope));
    if (app === undefined) return sw.clients.openWindow(url);
    try {
      const focused = await app.focus();
      return await (focused ?? app).navigate(url);
    } catch {
      return sw.clients.openWindow(url);
    }
  }

  // The worker URL carries the REST base and a project the person can read (`webPushPlace`).
  // A worker an older page registered may carry a project number: it names no project now, so nothing is sent.
  function subscriptionsUrl(): string | null {
    const params = new URL(sw.location.href).searchParams;
    const api = (params.get('api') ?? '/api/v2').replace(/\/+$/, '');
    const project = parseObjectId(params.get('project'));
    return project === null ? null : `${api}/notifications/push_subscriptions/prompt_lib/${encodeURIComponent(project)}`;
  }

  function send(method: 'POST' | 'DELETE', body: unknown): Promise<unknown> {
    const url = subscriptionsUrl();
    if (url === null) return Promise.resolve(undefined);
    return sw.fetch(url, {
      method,
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
  }

  // The push service replaced or expired the subscription: subscribe again and tell Main the new endpoint.
  async function onSubscriptionChange(event: SubscriptionChangeEventLike): Promise<void> {
    const old = event.oldSubscription ?? null;
    const next = event.newSubscription ?? (old === null ? null : await sw.registration.pushManager.subscribe(old.options));
    if (next === null) return;
    await send('POST', subscriptionBody(next));
    if (old !== null && old.endpoint !== next.endpoint) await send('DELETE', { endpoint: old.endpoint }).catch(() => undefined);
  }

  sw.addEventListener('install', () => {
    void sw.skipWaiting();
  });
  sw.addEventListener('activate', (event) => event.waitUntil(sw.clients.claim()));
  sw.addEventListener('push', (event) => event.waitUntil(onPush(readPayload(event))));
  sw.addEventListener('notificationclick', (event) => event.waitUntil(onClick(event)));
  sw.addEventListener('pushsubscriptionchange', (event) => event.waitUntil(onSubscriptionChange(event)));
}
