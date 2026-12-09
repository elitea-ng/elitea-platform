/**
 * The error screen's "Send report" in the desktop build (ADR-0058 E9.4b).
 *
 * `AppErrorBoundary`'s fallback sits outside the theme and i18n providers,
 * so this is plain markup, like the rest of the fallback: a button that asks
 * the desktop shell to open its dialog (`requestSendReport`; the dialog, with
 * the preview and Send, lives in the shell where the providers exist), shown
 * when the host holds a report to offer; when the organization forbids
 * reports, the reason in its place. Nothing outside the desktop build.
 */
import { useEffect, useState, type ReactNode } from 'react';

import { fetchDumpPreview, requestSendReport, type DumpPreview } from '@/shared/desktop/sendReport';
import { t } from '@/shared/i18n';
import { telemetryHost } from '@/shared/telemetry';

export function ErrorScreenSendReport(): ReactNode {
  const [preview, setPreview] = useState<DumpPreview | undefined>();
  useEffect(() => {
    const host = telemetryHost();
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
  }, []);
  if (preview === undefined) return null;
  if (preview.forbidden) {
    return (
      <p data-testid="error-boundary-send-report-forbidden">
        {t('app.errorBoundary.sendReportForbidden', 'Your organization has turned error reports off, so no report can be sent.')}
      </p>
    );
  }
  if (preview.report === null) return null;
  return (
    <button type="button" data-testid="error-boundary-send-report" onClick={requestSendReport}>
      {t('app.errorBoundary.sendReport', 'Send report')}
    </button>
  );
}
