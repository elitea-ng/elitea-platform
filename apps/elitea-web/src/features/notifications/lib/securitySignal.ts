/**
 * `security_signal` (ADR-0058 decision 9, E5.6b): the bell row of a
 * security signal notification route. The meta holds ids, enumerations, a
 * server-written sentence and a relative link that names the scope the
 * recipient may read:
 *
 *   /security/signals/<id>?scope=central                 a holder of security.signals.view
 *   /security/signals/<id>?scope=project&project=<id>    a project user named on a route
 *   /security/signals?scope=central                      the hour's "more signals" notice
 *
 * A central link opens the signals pages of the console (its own
 * single-page app under `/console`), but only once they are routed: the
 * row reads the same switch as the console's nav item
 * (`SECURITY_SIGNALS_CONSOLE`). A signal row opens that signal in the
 * Signals tab (`detail`, E5.4a); the "more signals" notice opens the Overview.
 * A project link has no web page yet (the project view of the
 * signals is a later story), so it reads as text too.
 * A link outside those shapes is never followed: the row only ever opens a
 * page this client builds itself.
 */
import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';
import type { SecuritySignalsConsole } from '@/shared/config/securitySignalsConsole';

import type { FullNotificationMeta } from '../api/normalize';

/** A signal event id is a UUID; anything else is not linked. */
const SIGNAL_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export type SecuritySignalTarget =
  | { readonly kind: 'console'; readonly href: string }
  | { readonly kind: 'none' };

/**
 * Where a click on a `security_signal` row goes. `consolePage` is the console
 * page's switch; tests pass their own.
 */
export function securitySignalTarget(meta: FullNotificationMeta | undefined, consolePage: SecuritySignalsConsole = SECURITY_SIGNALS_CONSOLE): SecuritySignalTarget {
  if (!consolePage.available) return { kind: 'none' };
  if (meta?.linkScope !== 'central' || typeof meta.link !== 'string') return { kind: 'none' };
  const list = `${consolePage.base}${consolePage.path}`;
  if (meta.kind === 'more_signals') return { kind: 'console', href: list };
  const id = meta.signalId;
  if (typeof id !== 'string' || !SIGNAL_ID.test(id)) return { kind: 'none' };
  // A build without one signal's page (`detail` false) opens the Overview,
  // never a page that does not exist.
  return { kind: 'console', href: consolePage.detail ? `${list}/${id}` : list };
}

export function securitySignalPerson(meta: FullNotificationMeta | undefined): string | null {
  const subject = meta?.subject;
  if (subject === undefined || subject === '' || subject === 'a person' || subject === 'platform') return null;
  return subject;
}
