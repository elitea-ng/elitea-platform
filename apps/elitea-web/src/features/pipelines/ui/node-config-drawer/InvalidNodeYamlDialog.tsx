import type { ReactNode } from 'react';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

export interface InvalidNodeYamlDialogProps {
  readonly open: boolean;
  readonly onKeepEditing: () => void;
  readonly onDiscard: () => void;
}

/** Shown when the node panel is left while its YAML view holds text that does not parse (#3785). */
export function InvalidNodeYamlDialog({ open, onKeepEditing, onDiscard }: InvalidNodeYamlDialogProps): ReactNode {
  return (
    <BaseModal
      open={open}
      onClose={onKeepEditing}
      onConfirm={onDiscard}
      title={t('pipelines.nodeConfigPanel.invalidYamlDialog.title', 'Invalid node YAML')}
      data-testid="pipeline-node-invalid-yaml-dialog"
      content={t(
        'pipelines.nodeConfigPanel.invalidYamlDialog.body',
        'The YAML of this node has errors and has not been applied. Keep editing to fix it, or discard the YAML changes.',
      )}
      actions={{
        cancelText: t('pipelines.nodeConfigPanel.invalidYamlDialog.keepEditing', 'Keep editing'),
        confirmText: t('pipelines.nodeConfigPanel.invalidYamlDialog.discard', 'Discard YAML changes'),
        alarm: true,
      }}
    />
  );
}
