import type { ReactNode } from 'react';

import type { Theme } from '@mui/material/styles';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { InboundWebhook } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { fullAddress, whenText } from '../model/address';

export interface SecretDialogProps {
  /** The webhook as the server answered, with its secret. */
  readonly webhook: InboundWebhook;
  readonly onClose: () => void;
}

const valueSx = (theme: Theme) => ({
  wordBreak: 'break-all',
  padding: 1,
  borderRadius: theme.vars.shape.radiusSm,
  backgroundColor: 'role.bg',
  color: 'role.textMuted',
});

interface CopyRowProps {
  readonly label: string;
  readonly value: string;
  readonly testId: string;
}

function CopyRow({ label, value, testId }: CopyRowProps): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <Typography variant="labelSmall" color="role.textMuted">
        {label}
      </Typography>
      <Typography variant="bodySmall" sx={valueSx} data-testid={testId}>
        {value}
      </Typography>
      <Box>
        <BaseBtn
          variant="secondary"
          size="small"
          onClick={() => void handleCopy(value)}
          aria-label={t('entities.inboundWebhook.secret.copyLabel', 'Copy {{what}}', { what: label.toLowerCase() })}
          data-testid={`${testId}-copy`}
        >
          {t('entities.inboundWebhook.secret.copy', 'Copy')}
        </BaseBtn>
      </Box>
    </Box>
  );
}

/**
 * The address and the secret of a webhook, once. No read returns the secret
 * again, and the platform keeps no copy a person can look at; the dialog says
 * so. The webhook has its own overlap line when a rotation keeps the old
 * secret for a while.
 */
export function SecretDialog({ webhook, onClose }: SecretDialogProps): ReactNode {
  const secret = webhook.secret ?? '';
  const until = webhook.previous_secret_valid_until;
  return (
    <BaseModal
      open
      variant="simple"
      title={t('entities.inboundWebhook.secret.title', 'Webhook secret')}
      onClose={onClose}
      data-testid="inbound-webhook-secret-dialog"
      actions={{
        node: (
          <BaseBtn variant="contained" onClick={onClose} data-testid="inbound-webhook-secret-done">
            {t('entities.inboundWebhook.secret.done', 'I have saved the secret')}
          </BaseBtn>
        ),
      }}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, padding: 2 }}>
          <Typography variant="bodyMedium" color="role.warning" data-testid="inbound-webhook-secret-once">
            {t('entities.inboundWebhook.secret.once', 'This secret is shown once. Copy it now and give it to the sender. It cannot be shown again.')}
          </Typography>
          <CopyRow label={t('entities.inboundWebhook.secret.address', 'Address')} value={fullAddress(webhook.address)} testId="inbound-webhook-secret-address" />
          {secret !== '' && <CopyRow label={t('entities.inboundWebhook.secret.secret', 'Secret')} value={secret} testId="inbound-webhook-secret-value" />}
          {webhook.secret_url !== undefined && (
            <CopyRow
              label={t('entities.inboundWebhook.secret.url', 'Address with the secret')}
              value={fullAddress(webhook.secret_url)}
              testId="inbound-webhook-secret-url"
            />
          )}
          {until !== undefined && (
            <Typography variant="bodySmall" color="role.textMuted" data-testid="inbound-webhook-secret-overlap">
              {t('entities.inboundWebhook.secret.overlap', 'The old secret keeps working until {{when}}. Update the sender before then.', {
                when: whenText(until, ''),
              })}
            </Typography>
          )}
        </Box>
      }
    />
  );
}
