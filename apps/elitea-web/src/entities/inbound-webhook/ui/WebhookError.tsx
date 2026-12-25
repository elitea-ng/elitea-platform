import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { connectionReasonText, connectionsRefusalOf, webhookErrorText } from '../model/errors';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';

export interface WebhookErrorProps {
  /** The error of the last refused call; nothing is drawn for undefined. */
  readonly error: unknown;
}

/**
 * The sentence for a refused call. A create or a move refused because a
 * connection of the version cannot be used with nobody to sign in lists each
 * connection and why, so the person knows which one to fix.
 */
export function WebhookError({ error }: WebhookErrorProps): ReactNode {
  if (error === undefined) return null;
  const refusal = connectionsRefusalOf(error);
  if (refusal === undefined) {
    return (
      <Typography variant="bodySmall" color="role.danger" role="alert" data-testid="inbound-webhook-error">
        {webhookErrorText(error)}
      </Typography>
    );
  }
  return (
    <Box role="alert" data-testid="inbound-webhook-error" sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      <Typography variant="bodySmall" color="role.danger">
        {t(
          'entities.inboundWebhook.error.connections',
          'A webhook runs with nobody to sign in. These connections of the version cannot be used that way. Change them, or remove the tool, and try again.',
        )}
      </Typography>
      <Box component="ul" sx={{ margin: 0, paddingInlineStart: 3 }} data-testid="inbound-webhook-connections">
        {(refusal.connections ?? []).map((connection) => (
          <Typography key={connection.tool_id} component="li" variant="bodySmall" color="role.danger">
            <ShortIds text={t('entities.inboundWebhook.connection.line', '{{type}} (tool {{id}}): {{reason}}', {
              type: connection.toolkit_type,
              id: connection.tool_id,
              reason: connectionReasonText(connection.reason),
            })} />
          </Typography>
        ))}
      </Box>
    </Box>
  );
}
