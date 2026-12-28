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
 * A project link opens the project's Security page in Settings
 * (`/settings/security`, E5.11), which shows the selected project.
 * A link outside those shapes is never followed: the row only ever opens a
 * page this client builds itself.
 */
import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';
import type { SecuritySignalsConsole } from '@/shared/config/securitySignalsConsole';

import type { FullNotificationMeta } from '../api/normalize';

/** A signal event id is a UUID; anything else is not linked. */
const SIGNAL_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const UUID = SIGNAL_ID;

export type SecuritySignalTarget =
  | { readonly kind: 'console'; readonly href: string }
  /** The project's own Security page (Settings), for a link of project scope. */
  | { readonly kind: 'project'; readonly path: string }
  | { readonly kind: 'none' };

/** The project's Security page: it lists the selected project's signals. */
const PROJECT_SECURITY_PATH = '/settings/security';

/**
 * Where a click on a `security_signal` row goes. `consolePage` is the console
 * page's switch; tests pass their own.
 */
export function securitySignalTarget(meta: FullNotificationMeta | undefined, consolePage: SecuritySignalsConsole = SECURITY_SIGNALS_CONSOLE): SecuritySignalTarget {
  // A project link is for a person named on a route of that project: its
  // Security page is the project's own list of signals. The page gets the
  // project's id so it can name it, or offer the switch, when another project
  // is selected; a link without a valid id still opens the page.
  if (meta?.linkScope === 'project' && typeof meta.link === 'string') return { kind: 'project', path: projectPath(meta) };
  if (meta === undefined || !consolePage.available || meta.linkScope !== 'central' || typeof meta.link !== 'string') return { kind: 'none' };
  return centralTarget(meta, consolePage);
}

/** The id the server's link names (`project=`), else the meta's: only a UUID is passed on. */
function linkedProjectId(meta: FullNotificationMeta): string | null {
  const fromLink = /[?&]project=([^&#]*)/.exec(meta.link ?? '')?.[1];
  for (const candidate of [fromLink, meta.projectId]) {
    if (typeof candidate === 'string' && UUID.test(candidate)) return candidate.toLowerCase();
  }
  return null;
}

function projectPath(meta: FullNotificationMeta): string {
  const id = linkedProjectId(meta);
  return id === null ? PROJECT_SECURITY_PATH : `${PROJECT_SECURITY_PATH}?project_id=${id}`;
}

function centralTarget(meta: FullNotificationMeta, consolePage: SecuritySignalsConsole): SecuritySignalTarget {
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
