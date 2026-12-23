/**
 * The confirmation before Run now: a check is a run that uses the project's
 * model budget, and an agent can be run again only after five minutes.
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

export interface MonitoringRunDialogProps {
  readonly agentName: string | undefined;
  readonly onConfirm: () => void;
  readonly onCancel: () => void;
}

export function MonitoringRunDialog({ agentName, onConfirm, onCancel }: MonitoringRunDialogProps): ReactNode {
  return (
    <BaseModal
      open={agentName !== undefined}
      title={t('features.agentMonitoring.runDialog.title', 'Run monitoring now?')}
      onClose={onCancel}
      onConfirm={onConfirm}
      data-testid="agent-monitoring-run-dialog"
      actions={{ confirmText: t('features.agentMonitoring.runDialog.confirm', 'Run now'), cancelText: t('features.agentMonitoring.runDialog.cancel', 'Cancel') }}
      content={
        <Typography variant="bodyMedium">
          {t(
            'features.agentMonitoring.runDialog.body',
            "The check for {{name}} uses this project's model budget: every answer it scores is a model call charged to the project. The agent can be run again after five minutes.",
            { name: agentName ?? '' },
          )}
        </Typography>
      }
    />
  );
}
