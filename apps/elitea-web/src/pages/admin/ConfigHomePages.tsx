/**
 * The tab pages that hold only the settings of their subject (issue 4788): the
 * MCP settings under Toolkits, the circuit breaker under Providers and models
 * and the signal settings under Security signals. Each is the shared form of
 * every section placed there (`configurationPlacement.ts`).
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { ConfigSectionsOnPage } from './ConfigSectionsOnPage';
import type { SectionHome } from './configurationPlacement';

function SettingsPage({ home, title, testId }: { readonly home: SectionHome; readonly title: string; readonly testId: string }): ReactNode {
  return (
    <DrawerPage sx={{ paddingY: 2, paddingX: 3, gap: 1.5 }} data-testid={testId}>
      <Typography variant="headingLarge" component="h1">
        {title}
      </Typography>
      <ConfigSectionsOnPage home={home} />
    </DrawerPage>
  );
}

export function AdminToolkitSettings(): ReactNode {
  return (
    <SettingsPage
      home="toolkits"
      testId="admin-toolkit-settings-page"
      title={t('pages.admin.toolkitSettings.title', 'Toolkit settings')}
    />
  );
}

export function AdminCircuitBreaker(): ReactNode {
  return (
    <SettingsPage
      home="providers-breaker"
      testId="admin-circuit-breaker-page"
      title={t('pages.admin.nav.circuitBreaker', 'Circuit breaker')}
    />
  );
}

export function AdminSecuritySignalSettings(): ReactNode {
  return <ConfigSectionsOnPage home="security-signals" />;
}
