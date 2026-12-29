/**
 * Settings › Webhooks: the webhooks the platform sends (Outgoing) and the
 * webhooks others call to start a run (Incoming, ADR-0069), one page with two
 * parts. Both parts are open to every member as before; each keeps its own
 * rights inside.
 */
import { lazy } from 'react';

import { t } from '@/shared/i18n';
import { SettingsTabbedPage, type SettingsTabDefinition } from '@/shared/ui/settings/SettingsTabbedPage';
import { WEBHOOK_TABS, resolveTab, type WebhookTab } from '@/shared/ui/settings/settingsTabs';

const Outgoing = lazy(() => import('./Webhooks').then((module) => ({ default: module.WebhooksContent })));
const Incoming = lazy(() => import('./InboundWebhooks').then((module) => ({ default: module.InboundWebhooksContent })));

export interface WebhooksPageProps {
  /** The raw `tab` search value. */
  readonly tab: string;
  readonly onSelect: (tab: WebhookTab) => void;
}

export function WebhooksPage({ tab, onSelect }: WebhooksPageProps) {
  const tabs: readonly SettingsTabDefinition<WebhookTab>[] = [
    { id: 'outgoing', label: t('pages.settings.webhooks.outgoing', 'Outgoing'), render: () => <Outgoing /> },
    { id: 'incoming', label: t('pages.settings.webhooks.incoming', 'Incoming'), render: () => <Incoming /> },
  ];
  const { active, showStrip } = resolveTab(tab, WEBHOOK_TABS, WEBHOOK_TABS);
  return (
    <SettingsTabbedPage
      tabs={tabs}
      active={active}
      fallback={tabs[0]!}
      showStrip={showStrip}
      ariaLabel={t('pages.settings.webhooks.parts', 'Webhooks')}
      onSelect={onSelect}
    />
  );
}
