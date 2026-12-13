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
 * A central link opens the signals pages of the admin console (its own
 * single-page app under `/admin/app`), but only once they are routed: the
 * row reads the same switch as the console's nav item
 * (`SECURITY_SIGNALS_CONSOLE`). The Overview is routed (E5.3); until one
 * signal's page is (`detail`, E5.4a), a signal row opens the Overview.
 * A project link has no web page yet (the project view of the
 * signals is a later story), so it reads as text too.
 * A link outside those shapes is never followed: the row only ever opens a
 * page this client builds itself.
 */
import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';
import type { SecuritySignalsConsole } from '@/shared/config/securitySignalsConsole';
import { t } from '@/shared/i18n';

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
  // Until one signal's page is routed (E5.4a, issue 2406) the row opens the
  // Overview, never a page that does not exist.
  return { kind: 'console', href: consolePage.detail ? `${list}/${id}` : list };
}

function severityTitle(severity: string | undefined): string {
  switch (severity) {
    case 'critical':
      return t('notifications.securitySignal.critical', 'Critical security signal');
    case 'high':
      return t('notifications.securitySignal.high', 'High security signal');
    case 'medium':
      return t('notifications.securitySignal.medium', 'Medium security signal');
    case undefined:
    default:
      return t('notifications.securitySignal.other', 'Security signal');
  }
}

/**
 * The person's name, when the server named one (a holder of the central
 * view, for a person who can still be named); null for "a person" or none.
 * It is shown in the bell row only, never in a system notification.
 */
export function securitySignalPerson(meta: FullNotificationMeta | undefined): string | null {
  const subject = meta?.subject;
  if (subject === undefined || subject === '' || subject === 'a person') return null;
  return subject;
}

/** The row's title and body. The body is the server's plain sentence. */
export function securitySignalText(meta: FullNotificationMeta | undefined): { readonly title: string; readonly body: string } {
  if (meta?.kind === 'more_signals') {
    return {
      title: t('notifications.securitySignal.more.title', 'More security signals'),
      body: meta.message ?? t('notifications.securitySignal.more.body', 'More signals arrived this hour than this route sends.'),
    };
  }
  return { title: severityTitle(meta?.severity), body: meta?.message ?? meta?.signalType ?? '' };
}
