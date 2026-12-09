/**
 * Settings › Troubleshoot's "Send report" (ADR-0058 E9.4b): shown when the
 * host holds a report to offer (the webview's latest error, or a crash dump
 * of an earlier run); the reason instead when the organization forbids
 * reports. The button opens the shell's dialog (`requestSendReport`).
 */
import Typography from '@mui/material/Typography';
import { useEffect, useState } from 'react';

import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { fetchDumpPreview, requestSendReport, type DumpPreview } from '@/shared/desktop/sendReport';
import { t } from '@/shared/i18n';
import { telemetryHost } from '@/shared/telemetry';
import { BaseBtn } from '@/shared/ui/BaseBtn';

export function SendReportButton({ invoke }: { readonly invoke?: HostInvoke | undefined }): React.JSX.Element | null {
  const host = invoke ?? telemetryHost();
  const [preview, setPreview] = useState<DumpPreview | undefined>();
  useEffect(() => {
    if (host === undefined) return undefined;
    let live = true;
    fetchDumpPreview(host)
      .then((answer) => {
        if (live) setPreview(answer);
      })
      .catch(() => undefined);
    return () => {
      live = false;
    };
  }, [host]);
  if (preview === undefined) return null;
  if (preview.forbidden) {
    return (
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="troubleshoot-send-report-forbidden">
        {t('desktop.sendReport.forbiddenShort', 'Error reports are turned off by your organization.')}
      </Typography>
    );
  }
  if (preview.report === null) return null;
  return (
    <BaseBtn variant="secondary" data-testid="troubleshoot-send-report" onClick={requestSendReport}>
      {t('desktop.sendReport.button', 'Send report')}
    </BaseBtn>
  );
}
