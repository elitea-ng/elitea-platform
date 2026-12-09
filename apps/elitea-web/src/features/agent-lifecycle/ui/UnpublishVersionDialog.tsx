import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';

import { t } from '@/shared/i18n';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';

interface UnpublishVersionDialogProps {
  readonly open: boolean;
  readonly entityName: string;
  readonly isUnpublishing: boolean;
  readonly onClose: () => void;
  readonly onConfirm: () => void;
}

/**
 * Unpublish confirms first (issue 3439), like the skill editor's Unpublish
 * (`features/skills/ui/SkillPublishControls.tsx`) and the old app's
 * `UnpublishConfirmModal`. Unpublish removes the agent from the Marketplace,
 * and every conversation started there from it stops accepting messages, so
 * a mis-click next to Share and Fork must not do it.
 */
export function UnpublishVersionDialog({
  open,
  entityName,
  isUnpublishing,
  onClose,
  onConfirm,
}: UnpublishVersionDialogProps): ReactNode {
  return (
    <DeleteEntityModal
      open={open}
      name={entityName}
      confirming={isUnpublishing}
      onClose={onClose}
      onConfirm={onConfirm}
      data-testid="agent-unpublish-confirm"
      copy={{
        title: t('features.agentLifecycle.unpublish.title', 'Unpublish version'),
        textContent: t('features.agentLifecycle.unpublish.text', 'Are you sure you want to unpublish '),
        confirmText: t('features.agentLifecycle.unpublish.confirm', 'Unpublish'),
      }}
      content={{
        extra: (
          <Alert
            severity="warning"
            sx={{ mt: 2 }}
          >
            {t(
              'features.agentLifecycle.unpublish.warning',
              'The version leaves the Marketplace, and conversations started from it there stop accepting messages.',
            )}
          </Alert>
        ),
      }}
    />
  );
}
