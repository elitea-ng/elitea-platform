/**
 * Console › Security › Security signals (ADR-0058 decision 9): ONE console
 * item whose pages are tabs. The parent route `/security/signals` renders
 * this frame, the page title and the tab strip, and its child routes render
 * under it (`./securityRoutes.tsx`). E5.3 (issue 2405) ships the Overview
 * as the index; Signals (E5.4a, issue 2406), Rules (E5.13c, issue 2675) and
 * Export (E5.10, issue 2412) each add a child route and one row of
 * `SECURITY_SIGNAL_TABS`.
 */
import type { ReactNode } from 'react';

import { Link, Outlet, useRouterState } from '@tanstack/react-router';

import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';

import { t } from '@/shared/i18n';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';

import { useHoldsSettings } from './useHoldsSettings';
import { AdminAccessLink } from './AdminAccessLink';
import { useAdminConfigSections } from './api/adminConfigurationApi';
import { useAdminConsole } from './api/adminConsoleApi';
import { sectionsAt } from './configurationPlacement';
import { SECURITY_SIGNAL_TABS } from './securitySignalTabs';

const tabSx = { textTransform: 'none', minHeight: '2.5rem' } as const;

export function AdminSecuritySignals(): ReactNode {
  const leaf = useRouterState({ select: (state) => state.matches.at(-1)?.routeId });
  const adminConsole = useAdminConsole();
  const hasSettings = sectionsAt(useAdminConfigSections({ enabled: useHoldsSettings() }).data ?? [], 'security-signals').length > 0;
  // A caller who may read a setting but not the signals gets the settings tab alone (issue 4788).
  const signalsOpen = adminConsole.itemLevel('security-signals') !== null;
  const tabs = SECURITY_SIGNAL_TABS.filter((tab) =>
    tab.settings === true ? hasSettings : signalsOpen && (tab.visible?.(adminConsole) ?? true),
  );
  const current = tabs.find((tab) => tab.routeId === leaf || (leaf !== undefined && tab.alsoOn?.includes(leaf) === true)) ?? tabs[0];
  return (
    <PageFrame>
      <PageHeader
        actions={<AdminAccessLink />}
        title={t('pages.admin.console.item.security-signals', 'Security signals')}
        subtitle={t(
          'pages.admin.securitySignals.subtitle',
          'The signals of every project and of the platform, and what is wrong with the setup that records them.',
        )}
      />
      <Tabs
        value={current?.routeId ?? false}
        aria-label={t('pages.admin.console.item.security-signals', 'Security signals')}
        data-testid="admin-security-signals-tabs"
        sx={{ minHeight: '2.5rem', flexShrink: 0 }}
      >
        {tabs.map((tab) => (
          <Tab
            key={tab.routeId}
            component={Link}
            to={tab.to}
            value={tab.routeId}
            label={tab.label()}
            data-testid={`admin-security-signals-tab-${tab.key}`}
            sx={tabSx}
          />
        ))}
      </Tabs>
      <Outlet />
    </PageFrame>
  );
}
