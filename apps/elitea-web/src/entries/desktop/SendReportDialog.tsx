/**
 * "Send report" (ADR-0058 §12, E9.4b): the preview of the one report on
 * offer, exactly the bytes a send posts, where it goes, and Send / Cancel.
 *
 * The host builds the report once (`telemetry_dump_preview`) and the send
 * names that preview's id (`telemetry_send_dump`): the text shown here is the
 * text posted, never a report built again at send time. A send goes at any
 * level (it is the person's own act), except when the organization forbids
 * reports, when the dialog says so and offers nothing.
 */
import Alert from '@mui/material/Alert';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import { useEffect, useState } from 'react';

import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { fetchDumpPreview, sendDump, type DumpPreview } from '@/shared/desktop/sendReport';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

type Phase = 'loading' | 'ready' | 'sending' | 'sent' | 'failed';

function describe(error: unknown): string {
  if (typeof error === 'string') return error;
  return error instanceof Error ? error.message : t('desktop.sendReport.failed', 'The report could not be sent.');
}

function Body({ preview, phase, error }: { readonly preview: DumpPreview | undefined; readonly phase: Phase; readonly error: string | undefined }): React.JSX.Element {
  if (phase === 'sent') {
    return <Alert severity="success" data-testid="send-report-sent">{t('desktop.sendReport.sent', 'Report sent. Thank you.')}</Alert>;
  }
  if (preview === undefined) {
    return <Typography variant="bodyMedium">{error ?? t('desktop.sendReport.loading', 'Preparing the report…')}</Typography>;
  }
  if (preview.noPolicy) {
    return <Alert severity="info" data-testid="send-report-no-policy">{t('desktop.sendReport.noPolicy', 'A report can be sent once the app has your organization’s settings. Sign in, then try again.')}</Alert>;
  }
  if (preview.forbidden) {
    return <Alert severity="info" data-testid="send-report-forbidden">{t('desktop.sendReport.forbidden', 'Your organization has turned error reports off, so no report can be sent.')}</Alert>;
  }
  if (preview.report === null) {
    return <Typography variant="bodyMedium" data-testid="send-report-none">{t('desktop.sendReport.none', 'There is no error report to send.')}</Typography>;
  }
  return (
    <Stack spacing={1.5}>
      <Typography variant="bodyMedium" data-testid="send-report-destination">
        {preview.destination === null
          ? t('desktop.sendReport.toServer', 'This report goes to your organization’s server. Nothing else is sent.')
          : t('desktop.sendReport.toDestination', 'This report goes to {{destination}}, your organization’s server. Nothing else is sent.', { destination: preview.destination })}
      </Typography>
      <Typography
        component="pre"
        variant="bodySmall"
        data-testid="send-report-preview"
        sx={{ m: 0, p: 1.5, maxHeight: '20rem', overflow: 'auto', fontFamily: 'monospace', whiteSpace: 'pre-wrap', wordBreak: 'break-word', userSelect: 'text' }}
      >
        {preview.report.text}
      </Typography>
      {error !== undefined && <Alert severity="error" data-testid="send-report-error">{error}</Alert>}
    </Stack>
  );
}

export function SendReportDialog({ invoke, onClose }: { readonly invoke: HostInvoke; readonly onClose: () => void }): React.JSX.Element {
  const [preview, setPreview] = useState<DumpPreview | undefined>();
  const [phase, setPhase] = useState<Phase>('loading');
  const [error, setError] = useState<string | undefined>();
  useEffect(() => {
    let live = true;
    // One preview per open: a late answer never replaces the report shown (the
    // id a send names) nor a phase a send has moved on.
    fetchDumpPreview(invoke)
      .then((answer) => {
        if (!live) return;
        setPreview((shown) => shown ?? answer);
        setPhase((current) => (current === 'loading' ? 'ready' : current));
      })
      .catch((failure: unknown) => {
        if (!live) return;
        setError(describe(failure));
        setPhase((current) => (current === 'loading' ? 'failed' : current));
      });
    return () => {
      live = false;
    };
  }, [invoke]);
  const report = preview?.forbidden === false && !preview.noPolicy ? preview.report : null;
  const send = (): void => {
    if (report === null) return;
    setPhase('sending');
    setError(undefined);
    sendDump(invoke, report.id)
      .then(() => setPhase('sent'))
      .catch((failure: unknown) => {
        // The host keeps the report held: Send tries the same bytes again.
        setError(describe(failure));
        setPhase('ready');
      });
  };
  const offered = report !== null && (phase === 'ready' || phase === 'sending');
  return (
    <BaseModal
      open
      title={t('desktop.sendReport.title', 'Send an error report')}
      onClose={onClose}
      {...(offered ? { onConfirm: send } : {})}
      actions={{
        confirmText: t('desktop.sendReport.send', 'Send'),
        cancelText: phase === 'sent' ? t('desktop.sendReport.close', 'Close') : t('desktop.sendReport.cancel', 'Cancel'),
        confirming: phase === 'sending',
      }}
      content={<Body preview={preview} phase={phase} error={error} />}
    />
  );
}
