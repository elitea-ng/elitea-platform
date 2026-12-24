import { splitAppLink } from '@/linking/appLinkPath';
import { type ObjectId, parseObjectId } from '@/api/ids';

/**
 * The deep link of a security signal notification (ADR-0058 E5.6b, E5.16).
 * The server writes a relative link that names the scope the recipient may
 * read (`services/elitea-main/internal/securitysignal/notify/bell.go`):
 *
 *   /security/signals/<id>?scope=central                 a holder of the central view
 *   /security/signals/<id>?scope=project&project=<id>    a project user named on a route
 *   /security/signals?scope=central                      the hour's "more signals" notice
 *
 * The app reads the same shapes with its scheme (`elitea://security/signals/…`).
 * A link outside them is never followed: the screen only ever calls the route
 * the link's scope names, so it never asks for a signal the viewer cannot read.
 */
export type SignalScope = { kind: 'central' } | { kind: 'project'; projectId: ObjectId };

export interface SignalLink {
  signalId: string;
  scope: SignalScope;
}

/** A signal event id is a UUID; anything else is not linked. */
export const SIGNAL_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** The scope a link's query names, or null when it names none the app reads. */
export function scopeOf(scope: string | null | undefined, project: string | null | undefined): SignalScope | null {
  if (scope === 'central') return { kind: 'central' };
  if (scope === 'project' && typeof project === 'string' && parseObjectId(project) !== null) return { kind: 'project', projectId: parseObjectId(project) as ObjectId };
  return null;
}

interface Parsed {
  /** The signal id, or null for the list link. */
  signalId: string | null;
  scope: SignalScope | null;
}

/**
 * Reads `[scheme://]security/signals[/<id>]?…` on the raw segments; null when the link is not
 * under `security`. Anything under it that is not exactly `security/signals` or
 * `security/signals/<id>` (a dot segment, an encoded slash, an extra segment, an id of another
 * shape) reads as the list link with no scope, which opens the inbox: never a fall-through.
 */
function parse(raw: string): Parsed | null {
  const link = splitAppLink(raw);
  if (link === null || link.namespace !== 'security') return null;
  const { segments } = link;
  const none: Parsed = { signalId: null, scope: null };
  if (link.unsafe || segments[0]!.toLowerCase() !== 'security' || segments[1]?.toLowerCase() !== 'signals' || segments.length > 3) return none;
  const params = new URLSearchParams(link.query);
  const scope = scopeOf(params.get('scope'), params.get('project'));
  const id = segments[2];
  if (id === undefined) return { signalId: null, scope };
  return SIGNAL_ID.test(id) ? { signalId: id.toLowerCase(), scope } : none;
}

/** The signal a link names with a scope the app reads, or null. */
export function parseSignalLink(raw: unknown): SignalLink | null {
  if (typeof raw !== 'string') return null;
  const parsed = parse(raw);
  return parsed?.signalId != null && parsed.scope !== null ? { signalId: parsed.signalId, scope: parsed.scope } : null;
}

/** The route parameters of a link's scope. */
export function signalParams(link: SignalLink): { scope: 'central' } | { scope: 'project'; project: string } {
  return link.scope.kind === 'central' ? { scope: 'central' } : { scope: 'project', project: String(link.scope.projectId) };
}

/** The app route of a signal: the read-only signal screen with its scope. */
export function signalRoute(link: SignalLink): string {
  const query = link.scope.kind === 'central' ? 'scope=central' : `scope=project&project=${link.scope.projectId}`;
  return `/security-signals/${link.signalId}?${query}`;
}

/**
 * The route a system link opens: the signal screen for a signal link, the
 * notifications inbox for the list link or any other link under `security`
 * (the phone has no signal list), null for a link outside `security`.
 */
export function routeForSignalLink(raw: string): string | null {
  const parsed = parse(raw);
  if (parsed === null) return null;
  return parsed.signalId !== null && parsed.scope !== null ? signalRoute({ signalId: parsed.signalId, scope: parsed.scope }) : '/notifications';
}
