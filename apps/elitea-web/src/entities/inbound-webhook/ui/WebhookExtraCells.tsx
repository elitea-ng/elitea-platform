import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { InboundWebhook } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { whenText } from '../model/address';
import { grantLine } from '../model/grantText';

/** What the webhook runs: the agent or pipeline and its version, by name. */
export function TargetCell({ webhook }: { readonly webhook: InboundWebhook }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
      <Typography variant="bodyMedium" sx={{ overflowWrap: 'anywhere' }}>
        {webhook.application_name ?? t('entities.inboundWebhook.table.unnamed', 'Unnamed')}
      </Typography>
      <Typography variant="bodySmall" color="role.textMuted" sx={{ overflowWrap: 'anywhere' }}>
        {webhook.version_name ?? ''}
      </Typography>
    </Box>
  );
}

/** The owner by name; a person who left the project shows as unknown, never as the raw id. */
export function OwnerCell({ webhook, owners }: { readonly webhook: InboundWebhook; readonly owners: ReadonlyMap<string, string> }): ReactNode {
  return (
    <Typography variant="bodyMedium" sx={{ overflowWrap: 'anywhere' }} data-testid={`inbound-webhook-owner-${webhook.id}`}>
      {owners.get(webhook.owner_id) ?? t('entities.inboundWebhook.table.ownerUnknown', 'Unknown member')}
    </Typography>
  );
}

/** Whether a run of the webhook asks, and if it was allowed not to, until when. An agent only: a pipeline webhook always asks. */
export function GrantCell({ webhook }: { readonly webhook: InboundWebhook }): ReactNode {
  if (webhook.target_kind === 'external_condition_recheck') {
    return (
      <Typography variant="bodySmall" color="role.textMuted">
        {t('entities.inboundWebhook.table.startsNoRun', 'Starts no run')}
      </Typography>
    );
  }
  if (webhook.target_kind !== 'agent') {
    return (
      <Typography variant="bodySmall" color="role.textMuted">
        {t('entities.inboundWebhook.table.pipelineAsks', 'Always asks')}
      </Typography>
    );
  }
  const grant = webhook.grant;
  if (grant === undefined) {
    return (
      <Typography variant="bodySmall" color="role.textMuted" data-testid={`inbound-webhook-grant-${webhook.id}`}>
        {t('entities.inboundWebhook.table.asks', 'Asks')}
      </Typography>
    );
  }
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column' }} data-testid={`inbound-webhook-grant-${webhook.id}`}>
      <Typography variant="bodySmall">{grantLine(grant.state, whenText(grant.expires_at, ''), grant.lapse_reason)}</Typography>
      {grant.state === 'active' && (
        <Typography variant="bodySmall" color="role.textMuted">
          {t('entities.inboundWebhook.table.toolCount', 'Tools named: {{n}}', { n: grant.tool_count })}
        </Typography>
      )}
    </Box>
  );
}
