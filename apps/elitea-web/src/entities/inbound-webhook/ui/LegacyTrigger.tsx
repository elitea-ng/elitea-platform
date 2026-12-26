import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { PipelineInboundTrigger } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { StatusChip } from '@/shared/ui/status-chip';

import { fullAddress, whenText } from '../model/address';
import { authModeLabel, providerLabel } from '../model/kinds';

export interface LegacyTriggerProps {
  readonly trigger: PipelineInboundTrigger | undefined;
  readonly isReadOnly: boolean;
  readonly busy: boolean;
  readonly onRevoke: () => void;
}

/**
 * The old trigger of the version, read only. Nothing about it can be changed
 * here, only revoked: it keeps working until the switch to webhooks, so it is
 * marked, with the time of its last call, to let the person replace it first.
 */
export function LegacyTrigger({ trigger, isReadOnly, busy, onRevoke }: LegacyTriggerProps): ReactNode {
  if (trigger === undefined) return null;
  return (
    <Box
      data-testid="inbound-webhook-legacy"
      sx={{ display: 'flex', flexDirection: 'column', gap: 1, padding: 2, borderRadius: (theme) => theme.vars.shape.radiusSm, border: 1, borderColor: 'role.border' }}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
        <Typography variant="labelMedium">{t('entities.inboundWebhook.legacy.title', 'Old trigger')}</Typography>
        <StatusChip tone="warning" variant="chip" label={t('entities.inboundWebhook.legacy.ends', 'Ends at the switch')} data-testid="inbound-webhook-legacy-ends" />
      </Box>
      <Typography variant="bodySmall" color="role.textMuted">
        {t(
          'entities.inboundWebhook.legacy.note',
          'This trigger was made before webhooks were their own resource. It still works and cannot be changed. Make a webhook for the sender, then revoke this trigger.',
        )}
      </Typography>
      {trigger.url !== undefined && (
        <Typography variant="bodySmall" sx={{ wordBreak: 'break-all' }} data-testid="inbound-webhook-legacy-address">
          {fullAddress(trigger.url)}
        </Typography>
      )}
      <Typography variant="bodySmall" color="role.textMuted">
        {t('entities.inboundWebhook.legacy.type', '{{provider}}, {{mode}}', {
          provider: providerLabel(trigger.provider ?? 'custom'),
          mode: authModeLabel(trigger.auth_mode ?? 'token'),
        })}
      </Typography>
      <Typography variant="bodySmall" color="role.textMuted" data-testid="inbound-webhook-legacy-last">
        {t('entities.inboundWebhook.legacy.last', 'Last call: {{when}}', {
          when: whenText(trigger.last_used_at, t('entities.inboundWebhook.table.never', 'Never')),
        })}
      </Typography>
      <Box>
        <BaseBtn variant="secondary" color="error" size="small" disabled={isReadOnly || busy} onClick={onRevoke} data-testid="inbound-webhook-legacy-revoke">
          {t('entities.inboundWebhook.legacy.revoke', 'Revoke old trigger')}
        </BaseBtn>
      </Box>
    </Box>
  );
}
