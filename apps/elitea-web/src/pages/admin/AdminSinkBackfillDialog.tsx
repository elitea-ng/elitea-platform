/**
 * Backfill one administrator sink (ADR-0058 E4.1b, the console form of
 * E4.17 issue 2666): `POST /console/audit_export/sinks/{sink_id}/backfill`
 * moves every position of the sink back to the first event at or after the
 * start, so the receiver gets that history again.
 *
 * The start is bounded by `main.auditExport.backfillMaxAge` (the settings
 * route's `backfill_max_age_seconds`), shown beside the field; a reason is
 * required; the dialog says what the request leaves in the audit trail. A
 * refusal the form can tell is shown before anything is sent; a route
 * refusal is shown with its stable code.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { useAdminConsole } from './api/adminConsoleApi';
import type { AuditExportSink } from './api/adminSecurityExportApi';
import { sinkRefusalOf, useBackfillExportSink, useExportSinkSettings } from './api/adminExportSinkWriteApi';
import { adminWritableWhen } from './adminWriteAccess';
import { backfillBody, backfillBound, validateBackfill, type BackfillForm } from './adminSinkBody';
import { routeRefusalText } from './adminSinkCopy';
import { errorText, SinkText } from './AdminSinkFields';
import { formatTimestamp } from './auditFormat';
import { exportActionsWritable } from './securityExportModel';

export interface AdminSinkBackfillDialogProps {
  readonly sink: AuditExportSink;
  readonly onClose: () => void;
}

const DEFAULT_MAX_AGE_SECONDS = 30 * 24 * 3600;

export function AdminSinkBackfillDialog({ sink, onClose }: AdminSinkBackfillDialogProps): ReactNode {
  const access = adminWritableWhen('security-signals', exportActionsWritable(useAdminConsole()));
  const settings = useExportSinkSettings(true);
  const backfill = access.guard(useBackfillExportSink());
  const [form, setForm] = useState<BackfillForm>({ from: '', reason: '' });
  const [showErrors, setShowErrors] = useState(false);
  const maxAge = settings.data?.backfill_max_age_seconds ?? DEFAULT_MAX_AGE_SECONDS;
  const now = new Date();
  const errors = validateBackfill(form, now, maxAge);
  const shown = showErrors ? errors : {};

  const submit = (): void => {
    if (Object.keys(errors).length > 0) {
      setShowErrors(true);
      return;
    }
    backfill.mutate({ id: sink.id, body: backfillBody(form) });
  };

  const refusal = backfill.isError
    ? routeRefusalText(
        sinkRefusalOf(backfill.error).code,
        sinkRefusalOf(backfill.error).sentence,
        t('pages.admin.sinkForm.backfill.error', 'The backfill could not be requested.'),
      )
    : undefined;

  return (
    <BaseModal
      open
      data-testid="sink-backfill-dialog"
      title={t('pages.admin.sinkForm.backfill.title', 'Backfill {{name}}', { name: sink.name })}
      onClose={onClose}
      onConfirm={backfill.data === undefined ? submit : onClose}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
          <Typography variant="bodyMedium" data-testid="sink-backfill-consequence">
            {t(
              'pages.admin.sinkForm.backfill.consequence',
              'The sink sends every event again from the start you choose. The request, with your reason, is written to the security audit trail and raises a platform.sink_changed signal.',
            )}
          </Typography>
          <SinkText
            label={t('pages.admin.sinkForm.backfill.from', 'Start')}
            value={form.from}
            onChange={(value) => setForm((previous) => ({ ...previous, from: value }))}
            testId="sink-backfill-from"
            type="datetime-local"
            required
            error={errorText(shown, 'from')}
            help={t('pages.admin.sinkForm.backfill.bound', 'No older than {{bound}}.', {
              bound: formatTimestamp(backfillBound(now, maxAge).toISOString()),
            })}
          />
          <SinkText
            label={t('pages.admin.sinkForm.reason', 'Reason')}
            value={form.reason}
            onChange={(value) => setForm((previous) => ({ ...previous, reason: value }))}
            testId="sink-backfill-reason"
            required
            error={errorText(shown, 'reason')}
          />
          {refusal === undefined ? null : (
            <Alert severity="error" data-testid="sink-backfill-refusal">
              {refusal}
            </Alert>
          )}
          {backfill.data === undefined ? null : (
            <Alert severity="success" data-testid="sink-backfill-result">
              {t('pages.admin.sinkForm.backfill.result', 'Moved back: {{positions}} stream positions.', {
                positions: backfill.data.positions,
              })}
            </Alert>
          )}
        </Box>
      }
      actions={{
        confirmText:
          backfill.data === undefined
            ? t('pages.admin.sinkForm.backfill.confirm', 'Backfill')
            : t('pages.admin.sinkForm.backfill.done', 'Done'),
        confirming: backfill.isPending,
        confirmDisabled: !access.writable,
      }}
    />
  );
}
