/**
 * Console › Configuration (issue 4788): the settings of the platform that have no
 * other subject. A plain list of names and one form; every other setting is on
 * the page of its subject (`configurationPlacement.ts`), and no row of this
 * list opens another page.
 */
import Alert from '@mui/material/Alert';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { ConfigSectionView } from './ConfigSectionView';
import type { SectionHome } from './configurationPlacement';
import { ConfigurationLayout } from './ConfigurationLayout';
import { ConfigurationSectionNav } from './ConfigurationSectionNav';
import { useAdminConfigurationPage } from './useAdminConfigurationPage';

/**
 * `homes` is the sections' places the page lists. The console route lists the settings that stay on
 * Configuration; a test of the shared form lists more, to reach a form without its page.
 */
export function AdminConfiguration() {
  return <AdminConfigurationOf />;
}

export function AdminConfigurationOf({ homes }: { readonly homes?: readonly SectionHome[] }) {
  return (
    <AdminWritable itemId={ADMIN_ITEM.configuration}>
      <ConfigurationPage {...(homes === undefined ? {} : { homes })} />
    </AdminWritable>
  );
}

function ConfigurationPage({ homes }: { readonly homes?: readonly SectionHome[] }) {
  const state = useAdminConfigurationPage(homes);
  const active = state.activeSection;

  return (
    <DrawerPage sx={{ paddingY: 2, paddingX: 3, gap: 1.5 }}>
      <Typography variant="headingLarge" component="h1">
        {t('pages.admin.configuration.title', 'Configuration')}
      </Typography>
      <AdminViewOnlyNotice />

      {state.isLoadingSections ? <LinearProgress /> : null}

      {state.sectionsError !== undefined ? (
        <Alert severity="warning" data-testid="admin-configuration-sections-error">
          {state.sectionsError === 'load'
            ? t('pages.admin.configuration.error.sections', 'Failed to load the configuration sections.')
            : state.sectionsError}
        </Alert>
      ) : null}

      {!state.isLoadingSections && state.sectionsError === undefined && active === undefined ? (
        <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }}>
          {t('pages.admin.configuration.empty', 'This deployment publishes no configuration sections.')}
        </Typography>
      ) : null}

      {active === undefined ? null : (
        <ConfigurationLayout
          activeId={active.id}
          nav={<ConfigurationSectionNav sections={state.sections} activeId={active.id} onSelect={state.onSelectSection} />}
        >
          <ConfigSectionView section={active} state={state} />
        </ConfigurationLayout>
      )}
    </DrawerPage>
  );
}

