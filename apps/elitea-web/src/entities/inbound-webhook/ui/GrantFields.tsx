import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';

import type { InboundWebhookGrantLimits } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { InputBase } from '@/shared/ui/InputBase';

import { residualRiskSentence } from '../model/grantText';
import type { GrantForm } from '../model/useGrantForm';

function Limit(props: { readonly form: GrantForm; readonly field: 'days' | 'perHour' | 'perDay'; readonly label: string; readonly max: number; readonly testId: string }): ReactNode {
  const { form, field, label, max, testId } = props;
  return (
    <InputBase
      label={label}
      type="number"
      value={form.text(field)}
      onChange={(event) => form.setText(field, event.target.value)}
      error={!form.valid(field)}
      slotProps={{ htmlInput: { 'data-testid': testId, min: 1, max } }}
    />
  );
}

/** The end date and the two limits, each capped at what the platform allows. */
export function GrantLimitFields({ form, limits }: { readonly form: GrantForm; readonly limits: InboundWebhookGrantLimits }): ReactNode {
  return (
    <Box sx={{ display: 'flex', gap: 2, flexWrap: 'wrap' }}>
      <Limit form={form} field="days" max={limits.max_days} testId="inbound-webhook-grant-days" label={t('entities.inboundWebhook.grant.days', 'Days it lasts (up to {{max}})', { max: limits.max_days })} />
      <Limit form={form} field="perHour" max={limits.max_runs_per_hour} testId="inbound-webhook-grant-per-hour" label={t('entities.inboundWebhook.grant.perHour', 'Runs an hour (up to {{max}})', { max: limits.max_runs_per_hour })} />
      <Limit form={form} field="perDay" max={limits.max_uses_per_day} testId="inbound-webhook-grant-per-day" label={t('entities.inboundWebhook.grant.perDay', 'Uses of a tool a day (up to {{max}})', { max: limits.max_uses_per_day })} />
    </Box>
  );
}

/**
 * What the owner accepts, in this order: the content of a send is not
 * bounded, making the grant replaces the secret, and then the boxes. The
 * boxes start empty; the confirm button stays off until they are ticked.
 */
export function GrantConfirmations({ form }: { readonly form: GrantForm }): ReactNode {
  return (
    <>
      <Typography variant="bodySmall" color="role.textMuted">
        {t('entities.inboundWebhook.grant.bounded', 'The content of what a tool sends to an allowed target is not bounded.')}
      </Typography>
      <Typography variant="bodyMedium" color="role.warning" data-testid="inbound-webhook-grant-replaces">
        {t('entities.inboundWebhook.grant.replaces', 'Allowing this replaces the secret of the webhook. The old secret stops working at once, and the new one is shown once, after you confirm. Update the sender then.')}
      </Typography>
      <FormControlLabel
        control={<BaseCheckbox checked={form.riskConfirmed} onChange={(event) => form.setRiskConfirmed(event.target.checked)} />}
        label={residualRiskSentence()}
      />
      {form.needsAnyTarget && (
        <FormControlLabel
          control={<BaseCheckbox checked={form.anyTargetConfirmed} onChange={(event) => form.setAnyTargetConfirmed(event.target.checked)} />}
          label={t('entities.inboundWebhook.grant.anyTargetConfirm', 'I accept that a tool with no list of allowed targets can reach every target its credential reaches.')}
        />
      )}
    </>
  );
}
