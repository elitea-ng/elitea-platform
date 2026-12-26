/**
 * Inbound webhooks of the selected project (ADR-0069): the page of Settings
 * that lists every webhook a member owns, and for a manager every member's,
 * with what each one runs, whether it runs without asking, the runs that
 * wait, and the old triggers that end at the switch. It is the same
 * `Webhooks` component the agent and pipeline editors show; here it is
 * given the whole project instead of one version.
 */
import type { ReactNode } from 'react';

import { Webhooks } from '@/entities/inbound-webhook';
import { t } from '@/shared/i18n';
import { SettingsPageTemplate } from '@/widgets/page-templates';
import { useSelectedProjectStore } from '@/widgets/app-shell';

export function InboundWebhooksContent(): ReactNode {
  const projectId = useSelectedProjectStore((state) => state.project?.id);
  return (
    <SettingsPageTemplate title={t('pages.settings.inboundWebhooks.title', 'Inbound webhooks')}>
      <Webhooks projectId={projectId === undefined ? undefined : String(projectId)} wholeProject isReadOnly={false} />
    </SettingsPageTemplate>
  );
}
