/**
 * The desktop shell's "Send report" dialog (ADR-0058 E9.4b), opened by any
 * "Send report" button in the window (`requestSendReport`): the error
 * screen's plain button, which sits outside the theme and i18n providers,
 * and Settings › Troubleshoot's. Mounted once in the shell, beside the app,
 * so it still opens when the app itself shows its error screen.
 */
import { useEffect, useState } from 'react';

import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { SEND_REPORT_EVENT } from '@/shared/desktop/sendReport';
import { telemetryHost } from '@/shared/telemetry';

import { SendReportDialog } from './SendReportDialog';

export function SendReportHost({ invoke }: { readonly invoke?: HostInvoke | undefined }): React.JSX.Element | null {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const onRequest = (): void => setOpen(true);
    window.addEventListener(SEND_REPORT_EVENT, onRequest);
    return () => window.removeEventListener(SEND_REPORT_EVENT, onRequest);
  }, []);
  const host = invoke ?? telemetryHost();
  if (!open || host === undefined) return null;
  return <SendReportDialog invoke={host} onClose={() => setOpen(false)} />;
}
