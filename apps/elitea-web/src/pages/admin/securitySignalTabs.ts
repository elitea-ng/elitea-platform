/**
 * The tabs of the Security signals item (ADR-0058 decision 9), in strip
 * order. Each is a child route of `/security/signals`
 * (`./securityRoutes.tsx`). A story that ships a tab adds its row here and
 * its route there, and changes nothing else.
 */
import { t } from '@/shared/i18n';

import type { AdminConsole } from './api/adminConsoleApi';
import { exportTabVisible } from './securityExportModel';

export interface SecuritySignalTab {
  /** The test id suffix: `admin-security-signals-tab-<key>`. */
  readonly key: string;
  /** The router's id of the child route; the index child's ends in `/`. */
  readonly routeId: string;
  /** Where the tab links. */
  readonly to: string;
  readonly label: () => string;
  /** Other child routes that show this tab as the current one. */
  readonly alsoOn?: readonly string[];
  /** Whether the strip shows the tab; shown when absent. Presentation only: the routes keep their gates. */
  readonly visible?: (adminConsole: AdminConsole) => boolean;
}

export const SECURITY_SIGNAL_TABS: readonly SecuritySignalTab[] = [
  {
    key: 'overview',
    routeId: '/security/signals/',
    to: '/security/signals',
    label: () => t('pages.admin.securitySignals.tab.overview', 'Overview'),
  },
  {
    key: 'signals',
    routeId: '/security/signals/list',
    to: '/security/signals/list',
    label: () => t('pages.admin.securitySignals.tab.signals', 'Signals'),
    // One signal's address redirects into the tab; while it does, the tab is current.
    alsoOn: ['/security/signals/$signalId'],
  },
  {
    key: 'rules',
    routeId: '/security/signals/rules',
    to: '/security/signals/rules',
    label: () => t('pages.admin.securitySignals.tab.rules', 'Rules'),
  },
  {
    key: 'responses',
    routeId: '/security/signals/responses',
    to: '/security/signals/responses',
    label: () => t('pages.admin.securitySignals.tab.responses', 'Responses'),
  },
  {
    key: 'export',
    routeId: '/security/signals/export',
    to: '/security/signals/export',
    label: () => t('pages.admin.securitySignals.tab.export', 'Export'),
    visible: exportTabVisible,
  },
];
