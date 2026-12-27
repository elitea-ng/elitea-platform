/**
 * Console › Platform › Client applications (ADR-0059 decision 6; R3.6, issue
 * 2537): the native client registry and the Microsoft app registrations, as
 * two tabs of one item. Both used to be sections of the Configuration page,
 * which now sends the operator here.
 *
 * The server keeps the `native_clients` and `microsoft_apps` managed
 * surfaces until R4.9 (issue 2623). Each editor brings its own read-only
 * wrapper for the `client-applications` item.
 */
import { useState } from 'react';

import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { useHoldsSettings } from './useHoldsSettings';
import { AdminMicrosoftAppsEditor } from './AdminMicrosoftAppsEditor';
import { AdminNativeClientsEditor } from './AdminNativeClientsEditor';
import { ConfigSectionsOnPage } from './ConfigSectionsOnPage';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminItemAccess } from './adminWriteAccess';
import { useAdminConfigSections } from './api/adminConfigurationApi';
import { readAdminDeepLink } from './adminDeepLink';
import { sectionsAt } from './configurationPlacement';

type ClientApplicationsTab = 'native' | 'microsoft' | 'settings';

/** The tabs a caller is shown: the registries by the item, the settings by the settings they may read (issue 4788). */
function shownTabs(registries: boolean, settings: boolean): readonly ClientApplicationsTab[] {
  return [...(registries ? (['native', 'microsoft'] as const) : []), ...(settings ? (['settings'] as const) : [])];
}

function TabBody({ tab }: { readonly tab: ClientApplicationsTab }) {
  if (tab === 'settings') return <ConfigSectionsOnPage home="client-applications" />;
  return tab === 'native' ? <AdminNativeClientsEditor /> : <AdminMicrosoftAppsEditor />;
}

const TAB_NATIVE: ClientApplicationsTab = 'native';
const TAB_MICROSOFT: ClientApplicationsTab = 'microsoft';
const TAB_SETTINGS: ClientApplicationsTab = 'settings';

export function AdminClientApplications() {
  const [chosen, setTab] = useState<ClientApplicationsTab | undefined>(undefined);
  const sections = sectionsAt(useAdminConfigSections({ enabled: useHoldsSettings() }).data ?? [], 'client-applications');
  const registries = useAdminItemAccess(ADMIN_ITEM.clientApplications) !== 'none';
  const tabs = shownTabs(registries, sections.length > 0);
  // An old address of one of the settings (`#cloud_executor`) opens the settings tab.
  const linked = sections.some((section) => section.id === readAdminDeepLink().hash) ? 'settings' : undefined;
  const requested = chosen ?? linked;
  const tab = tabs.find((entry) => entry === requested) ?? tabs[0];
  return (
    <DrawerPage sx={{ padding: '1rem 1.5rem', gap: '0.75rem' }} data-testid="admin-client-applications-page">
      <Typography variant="headingLarge" component="h1">
        {t('pages.admin.nav.clientApplications', 'Client applications')}
      </Typography>
      <Tabs
        value={tab ?? false}
        onChange={(_event, value: ClientApplicationsTab) => {
          setTab(value);
        }}
      >
        {tabs.includes(TAB_NATIVE) ? (
          <Tab
            value="native"
            label={t('pages.admin.clientApplications.tab.native', 'Native clients')}
            sx={{ textTransform: 'none' }}
            data-testid="admin-client-applications-tab-native"
          />
        ) : null}
        {tabs.includes(TAB_MICROSOFT) ? (
          <Tab
            value="microsoft"
            label={t('pages.admin.clientApplications.tab.microsoft', 'Microsoft apps')}
            sx={{ textTransform: 'none' }}
            data-testid="admin-client-applications-tab-microsoft"
          />
        ) : null}
        {tabs.includes(TAB_SETTINGS) ? (
          <Tab
            value="settings"
            label={t('pages.admin.clientApplications.tab.settings', 'Settings')}
            sx={{ textTransform: 'none' }}
            data-testid="admin-client-applications-tab-settings"
          />
        ) : null}
      </Tabs>
      {tab === undefined ? null : <TabBody tab={tab} />}
    </DrawerPage>
  );
}
