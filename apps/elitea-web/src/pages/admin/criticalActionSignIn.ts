/**
 * A critical action across a fresh sign-in (ADR-0059 R4.1, issue 2547).
 *
 * The server asks for a recent sign-in on every `critical` action of the
 * action table: 401 `reauthentication_required`, with the limit and the
 * sign-in that renews this session. The console then:
 *
 *  1. keeps the refused write exactly as it was sent (method, path, the
 *     caller's headers and the JSON body, so the reason the person gave in
 *     `AdminDangerousActionDialog` travels with it), in this tab's
 *     sessionStorage, read once and for ten minutes at most
 *     (`saveReauthenticationDraft`);
 *  2. sends the person through that sign-in (`max_age` for OIDC, ForceAuthn
 *     for SAML, the password for Form) and back to the same page;
 *  3. on return, offers to finish the action (`CriticalActionReplayDialog`):
 *     one click sends the same write again, now from a recent sign-in.
 *
 * Some critical routes are never replayed (`REPEAT_ONLY_ACTIONS`): their body
 * carries a credential (a provider key, an identity provider secret), which
 * must not sit in storage, or their answer shows a secret once (a SCIM
 * client token), which only the page can show. For those the console keeps
 * nothing but the action's name: after the sign-in it asks the person to
 * repeat the action on the page.
 *
 * Only a write whose path is a `critical` entry of the action table is kept:
 * the registry (`./adminDangerousActions.json`) is the server's table, so a
 * page cannot replay anything else through this, and a restored draft that
 * names any other path is dropped.
 */
import { reauthenticationUrl, recentSignInRequest, saveReauthenticationDraft, takeReauthenticationDraft } from '@/shared/api/auth/reauthentication';
import { EliteaApiError, type ReplayableRequest } from '@/shared/api/generated/mutator';
import type { HttpMethod } from '@/shared/api/http';

import type { DangerousActionKey } from './adminDangerousAction';
import registry from './adminDangerousActions.json';

const DRAFT_KEY = 'admin-critical-action';

/** The API prefix of the registry's patterns; the mutator's paths start after it. */
const API_PREFIX = '/api/v2';

/**
 * The critical actions whose route is never replayed: the body holds a
 * credential (a provider key, an identity provider secret), or the answer
 * shows a secret once (a SCIM client token). A route is never replayed when
 * any of its critical actions is listed.
 */
const REPEAT_ONLY_ACTIONS: ReadonlySet<DangerousActionKey> = new Set<DangerousActionKey>([
  'POST /api/v2/admin/gateway/providers',
  'PUT /api/v2/admin/gateway/providers/{configID} route',
  'PUT /api/v2/admin/identity_providers/administration/{key} trust',
  'PUT /api/v2/admin/identity_providers/administration/{key} disable',
  'POST /api/v2/admin/scim_clients/administration',
  'POST /api/v2/admin/scim_clients/administration/{id}/rotate',
]);

interface CriticalRoute {
  /** The action's name: its registry key, or "METHOD pattern" for a route with several critical outcomes. */
  readonly label: string;
  readonly method: string;
  readonly pattern: RegExp;
  readonly repeatOnly: boolean;
}

function patternOf(path: string): RegExp {
  const source = path
    .split('/')
    .map((segment) => (/^\{[^}]+\}$/.test(segment) ? '[^/]+' : segment.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))
    .join('/');
  return new RegExp(`^${source}/?$`);
}

/**
 * The critical routes of the registry, one per method and pattern. A route
 * with several critical outcomes the path cannot tell apart (an identity
 * provider save: trust or disable) is named by the route alone, so the
 * dialog never names the wrong one.
 */
function criticalRoutes(): readonly CriticalRoute[] {
  const keysByRoute = new Map<string, string[]>();
  for (const [key, level] of Object.entries(registry.actions)) {
    if (level !== 'critical') continue;
    const [method = '', path = ''] = key.split(' ');
    const route = `${method} ${path}`;
    keysByRoute.set(route, [...(keysByRoute.get(route) ?? []), key]);
  }
  return [...keysByRoute.entries()].map(([route, keys]) => {
    const [method = '', path = ''] = route.split(' ');
    return {
      label: keys.length === 1 ? (keys[0] ?? route) : route,
      method,
      pattern: patternOf(path.startsWith(API_PREFIX) ? path.slice(API_PREFIX.length) : path),
      repeatOnly: keys.some((key) => REPEAT_ONLY_ACTIONS.has(key as DangerousActionKey)),
    };
  });
}

const CRITICAL_ROUTES = criticalRoutes();

function criticalRouteOf(method: string, url: string): CriticalRoute | null {
  const path = url.split('?')[0] ?? '';
  return CRITICAL_ROUTES.find((route) => route.method === method && route.pattern.test(path)) ?? null;
}

/** The name of the critical action a write reaches, or `null`. */
export function criticalActionOf(method: string, url: string): string | null {
  return criticalRouteOf(method, url)?.label ?? null;
}

/**
 * A refused critical write kept across the sign-in, and the page it returns
 * to. `request` is absent for a route that is never replayed: the person
 * repeats the action on the page.
 */
export interface CriticalActionReplay {
  readonly action: string;
  readonly request?: ReplayableRequest | undefined;
  readonly page: string;
}

/** Navigation seam, so tests do not navigate jsdom. */
export interface SignInNavigator {
  readonly assign: (url: string) => void;
  readonly currentPath: () => string;
}

/**
 * What a failure means for the round trip:
 * - `none`: not a recent-sign-in 401 to a critical write; the page shows its usual message;
 * - `started`: the write is kept and the browser is on its way to the sign-in;
 * - `unavailable`: a recent sign-in is needed, but this session has none to
 *   renew (a sealed session); the page shows the server's message.
 */
export type CriticalSignInOutcome = 'none' | 'started' | 'unavailable';

export function signInAgainForCriticalAction(error: unknown, navigator: SignInNavigator): CriticalSignInOutcome {
  const asked = recentSignInRequest(error);
  if (asked === null || !(error instanceof EliteaApiError) || error.request === undefined) return 'none';
  const route = criticalRouteOf(error.request.method, error.request.url);
  if (route === null) return 'none';
  const page = navigator.currentPath();
  const url = reauthenticationUrl(asked, page);
  if (url === null) return 'unavailable';
  const kept: CriticalActionReplay = route.repeatOnly
    ? { action: route.label, page }
    : { action: route.label, request: error.request, page };
  saveReauthenticationDraft(DRAFT_KEY, kept);
  navigator.assign(url);
  return 'started';
}

const METHODS: readonly HttpMethod[] = ['POST', 'PUT', 'PATCH', 'DELETE'];

function isHeaders(value: unknown): value is Record<string, string> {
  return (
    typeof value === 'object' && value !== null && Object.values(value).every((item) => typeof item === 'string')
  );
}

function requestOf(raw: unknown): ReplayableRequest | null {
  if (typeof raw !== 'object' || raw === null) return null;
  const { method, url, headers, body } = raw as Partial<Record<keyof ReplayableRequest, unknown>>;
  const known = METHODS.find((candidate) => candidate === method);
  if (known === undefined || typeof url !== 'string' || !url.startsWith('/')) return null;
  if (headers !== undefined && !isHeaders(headers)) return null;
  if (body !== undefined && typeof body !== 'string') return null;
  return { method: known, url, headers, body };
}

/** The path of a page, without its query: a page may rewrite its query on load. */
function pathOf(page: string): string {
  return page.split('?')[0] ?? '';
}

/** A kept write that still names a critical route the console replays, or `null`. */
function replayedWrite(raw: Partial<Record<keyof CriticalActionReplay, unknown>>, page: string): CriticalActionReplay | null {
  const request = requestOf(raw.request);
  if (request === null) return null;
  const route = criticalRouteOf(request.method, request.url);
  if (route === null || route.repeatOnly || route.label !== raw.action) return null;
  return { action: route.label, request, page };
}

/** A kept action of a route that is never replayed, or `null`. */
function repeatedAction(raw: Partial<Record<keyof CriticalActionReplay, unknown>>, page: string): CriticalActionReplay | null {
  const route = CRITICAL_ROUTES.find((candidate) => candidate.repeatOnly && candidate.label === raw.action);
  return route === undefined ? null : { action: route.label, page };
}

/**
 * The kept action for the page now open, read ONCE, or `null`: none, older
 * than ten minutes, malformed, for another page, or not a critical route.
 */
export function takeCriticalActionReplay(page: string): CriticalActionReplay | null {
  const raw = takeReauthenticationDraft(DRAFT_KEY) as Partial<Record<keyof CriticalActionReplay, unknown>> | undefined;
  if (raw === undefined || raw === null || typeof raw !== 'object') return null;
  if (typeof raw.page !== 'string' || pathOf(raw.page) !== pathOf(page)) return null;
  return raw.request === undefined ? repeatedAction(raw, page) : replayedWrite(raw, page);
}
