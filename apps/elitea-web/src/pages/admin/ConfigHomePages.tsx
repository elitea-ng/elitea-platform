/**
 * The tab pages that hold only the settings of their subject (issue 4788): the
 * MCP settings under Toolkits, the signal settings under Security signals. Each is the shared form of
 * every section placed there (`configurationPlacement.ts`).
 */
import type { ReactNode } from 'react';

import { t } from '@/shared/i18n';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';

import { ConfigSectionsOnPage } from './ConfigSectionsOnPage';
import { ItemTabsSlot } from './itemTabsSlot';
import type { SectionHome } from './configurationPlacement';

function SettingsPage({ home, title }: { readonly home: SectionHome; readonly title: string }): ReactNode {
  return (
    <PageFrame>
      <PageHeader title={title} />
      <ItemTabsSlot />
      <ConfigSectionsOnPage home={home} />
    </PageFrame>
  );
}

export function AdminToolkitSettings(): ReactNode {
  return (
    <SettingsPage
      home="toolkits"
      title={t('pages.admin.toolkitSettings.title', 'Toolkit settings')}
    />
  );
}

export function AdminSecuritySignalSettings(): ReactNode {
  return <ConfigSectionsOnPage home="security-signals" />;
}
