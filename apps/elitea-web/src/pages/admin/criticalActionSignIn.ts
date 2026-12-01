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
 * Only a write whose path is a `critical` entry of the action table is kept:
 * the registry (`./adminDangerousActions.json`) is the server's table, so a
 * page cannot replay anything else through this, and a restored draft that
 * names any other path is dropped.
 */
import { reauthenticationUrl, recentSignInRequest, saveReauthenticationDraft, takeReauthenticationDraft } from '@/shared/api/auth/reauthentication';
import { EliteaApiError, type ReplayableRequest } from '@/shared/api/generated/mutator';
import type { HttpMethod } from '@/shared/api/http';

import registry from './adminDangerousActions.json';

const DRAFT_KEY = 'admin-critical-action';

/** The API prefix of the registry's patterns; the mutator's paths start after it. */
const API_PREFIX = '/api/v2';

interface CriticalRoute {
  readonly key: string;
  readonly method: string;
  readonly pattern: RegExp;
}

function patternOf(path: string): RegExp {
  const source = path
    .split('/')
    .map((segment) => (/^\{[^}]+\}$/.test(segment) ? '[^/]+' : segment.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))
    .join('/');
  return new RegExp(`^${source}/?$`);
}

/** The critical routes of the registry, by method and path pattern. */
const CRITICAL_ROUTES: readonly CriticalRoute[] = Object.entries(registry.actions)
  .filter(([, level]) => level === 'critical')
  .map(([key]) => {
    const [method = '', path = ''] = key.split(' ');
    return { key, method, pattern: patternOf(path.startsWith(API_PREFIX) ? path.slice(API_PREFIX.length) : path) };
  });

/** The registry key of the critical route a write reaches, or `null`. */
export function criticalActionOf(method: string, url: string): string | null {
  const path = url.split('?')[0] ?? '';
  return CRITICAL_ROUTES.find((route) => route.method === method && route.pattern.test(path))?.key ?? null;
}

/** A refused critical write kept across the sign-in, and the page it returns to. */
export interface CriticalActionReplay {
  readonly action: string;
  readonly request: ReplayableRequest;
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
  const action = criticalActionOf(error.request.method, error.request.url);
  if (action === null) return 'none';
  const page = navigator.currentPath();
  const url = reauthenticationUrl(asked, page);
  if (url === null) return 'unavailable';
  saveReauthenticationDraft(DRAFT_KEY, { action, request: error.request, page } satisfies CriticalActionReplay);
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

/**
 * The kept write for the page now open, read ONCE, or `null`: none, older
 * than ten minutes, malformed, for another page, or not a critical route.
 */
export function takeCriticalActionReplay(page: string): CriticalActionReplay | null {
  const raw = takeReauthenticationDraft(DRAFT_KEY) as Partial<Record<keyof CriticalActionReplay, unknown>> | undefined;
  if (raw === undefined || raw === null || typeof raw !== 'object') return null;
  const request = requestOf(raw.request);
  if (request === null || raw.page !== page) return null;
  const action = criticalActionOf(request.method, request.url);
  if (action === null || action !== raw.action) return null;
  return { action, request, page };
}
