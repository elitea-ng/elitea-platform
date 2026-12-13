/**
 * The tabs of the Security signals item (ADR-0058 decision 9), in strip
 * order. Each is a child route of `/security/signals`
 * (`./securityRoutes.tsx`). A story that ships a tab adds its row here and
 * its route there, and changes nothing else.
 */
import { t } from '@/shared/i18n';

export interface SecuritySignalTab {
  /** The test id suffix: `admin-security-signals-tab-<key>`. */
  readonly key: string;
  /** The router's id of the child route; the index child's ends in `/`. */
  readonly routeId: string;
  /** Where the tab links. */
  readonly to: string;
  readonly label: () => string;
}

export const SECURITY_SIGNAL_TABS: readonly SecuritySignalTab[] = [
  {
    key: 'overview',
    routeId: '/security/signals/',
    to: '/security/signals',
    label: () => t('pages.admin.securitySignals.tab.overview', 'Overview'),
  },
];
