import type { ReactNode } from 'react';
import { useMemo } from 'react';

import { Webhooks } from '@/entities/inbound-webhook';
import { t } from '@/shared/i18n';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import type { VersionId } from '@elitea/client-core/ids';

export interface EditApplicationTriggersPanelProps {
  readonly projectId: string | undefined;
  readonly versionId: VersionId | undefined;
  readonly isReadOnly: boolean;
}

/**
 * "Webhooks" — the agent's inbound webhooks (ADR-0069), the agent twin of the
 * pipeline editor's "Triggers & schedules" section. The component is the same
 * one: `entities/inbound-webhook`.
 *
 * An agent version has webhooks only. The schedule stays a pipeline facility:
 * an agent answers a message, and a cron has none to give it.
 *
 * The section renders nothing until the version is resolved: a "create"
 * button for a version id the page does not have could not work.
 */
export function EditApplicationTriggersPanel({
  projectId,
  versionId,
  isReadOnly,
}: EditApplicationTriggersPanelProps): ReactNode {
  const items = useMemo(
    () => [
      {
        title: t('pages.agents.editApplication.webhooks.title', 'Webhooks'),
        // Keyed by the version: the panel stays mounted when the editor
        // switches versions, and an open dialog must not carry over.
        content: <Webhooks key={versionId} projectId={projectId} versionId={versionId} kind="agent" isReadOnly={isReadOnly} />,
      },
    ],
    [isReadOnly, versionId, projectId],
  );
  if (projectId === undefined || versionId === undefined) return null;
  return <BasicAccordion items={items} data-testid="edit-application-triggers-panel" />;
}
