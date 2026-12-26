import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { LegacyInboundTrigger } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

import { whenText } from '../model/address';
import { authModeLabel, providerLabel } from '../model/kinds';

export interface LegacyTriggerListProps {
  readonly triggers: readonly LegacyInboundTrigger[];
  readonly truncated: boolean;
}

/**
 * The old triggers of the project, read only: what each one starts, who made
 * it and when it was last called. No address and no secret are shown, because
 * the server does not send them. Nothing here can be changed; a trigger is
 * revoked from the version it belongs to, and it ends at the switch.
 */
export function LegacyTriggerList({ triggers, truncated }: LegacyTriggerListProps): ReactNode {
  if (triggers.length === 0) return null;
  return (
    <Box
      component="section"
      aria-label={t('entities.inboundWebhook.legacy.listTitle', 'Old triggers')}
      data-testid="inbound-webhook-legacy-list"
      sx={{ display: 'flex', flexDirection: 'column', gap: 1, padding: 2, borderRadius: (theme) => theme.vars.shape.radiusSm, border: 1, borderColor: 'role.border' }}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
        <Typography variant="labelMedium">{t('entities.inboundWebhook.legacy.listTitle', 'Old triggers')}</Typography>
        <StatusChip tone="warning" variant="chip" label={t('entities.inboundWebhook.legacy.ends', 'Ends at the switch')} />
      </Box>
      <Typography variant="bodySmall" color="role.textMuted">
        {t(
          'entities.inboundWebhook.legacy.listNote',
          'These triggers were made before webhooks were their own resource. They still work and cannot be changed here. Make a webhook for each sender in the editor of its version, then revoke the trigger there.',
        )}
      </Typography>
      <Box component="ul" sx={{ margin: 0, padding: 0, listStyle: 'none', display: 'flex', flexDirection: 'column', gap: 1 }}>
        {triggers.map((trigger) => (
          <Box component="li" key={trigger.version_id} data-testid={`inbound-webhook-legacy-${trigger.version_id}`}>
            <Typography variant="bodyMedium">
              {t('entities.inboundWebhook.legacy.rowName', '{{app}}, version {{version}}', { app: trigger.application_name, version: trigger.version_name })}
            </Typography>
            <Typography variant="bodySmall" color="role.textMuted">
              {t('entities.inboundWebhook.legacy.type', '{{provider}}, {{mode}}', { provider: providerLabel(trigger.provider), mode: authModeLabel(trigger.auth_mode) })}
              {' · '}
              {t('entities.inboundWebhook.legacy.last', 'Last call: {{when}}', { when: whenText(trigger.last_used_at, t('entities.inboundWebhook.table.never', 'Never')) })}
            </Typography>
          </Box>
        ))}
      </Box>
      {truncated && (
        <Typography variant="bodySmall" color="role.warning">
          {t('entities.inboundWebhook.legacy.truncated', 'Only the newest 500 old triggers are shown.')}
        </Typography>
      )}
    </Box>
  );
}
