/**
 * Console › Security signals › Export (ADR-0058 section 6 and decision 9,
 * E5.10, issue 2412): whether the SIEM gets its events. Every operator and
 * administrator sink of `GET /console/audit_export/sinks` (E4.3b) with its
 * status, identity mode, last delivery, dead letters and last error; "Send
 * test event"; the banner of a sink that receives no signals (from the
 * posture route's `sink_signals_off` entries, `./securityExportModel`); and
 * the paused state of a refused credential with its re-drive (E4.16).
 *
 * Creating, editing, backfilling and deleting an administrator sink are
 * E4.17 (issue 2666, `./AdminSinkActions`). The sink route needs
 * `security.export.manage`; its 403 is the needs-permission state, never an
 * empty list. Lag and backlog per sink are not on the read
 * route yet (issue 3634).
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { isRefusal } from './accessRead';
import { useExportSinks, type AuditExportSink } from './api/adminSecurityExportApi';
import { useSecuritySignalPosture } from './api/adminSecuritySignalsApi';
import { AdminSinkAddButton, AdminSinkRowActions } from './AdminSinkActions';
import { SecurityExportSink } from './SecurityExportSink';
import { sinkSignalsOff } from './securityExportModel';
import { SecurityPanel } from './SecurityPanel';

function SinkList({ sinks }: { readonly sinks: readonly AuditExportSink[] }): ReactNode {
  const posture = useSecuritySignalPosture();
  // The posture entries are the effective switch. No banner until the read
  // settles, so none flashes; if it failed the sink's own setting stands in.
  const signalsOff = (sink: AuditExportSink) =>
    posture.isPending ? null : sinkSignalsOff(sink, posture.isSuccess ? posture.data : undefined);
  const add = (
    <Box sx={{ display: 'flex', justifyContent: 'flex-end' }}>
      <AdminSinkAddButton sinks={sinks} />
    </Box>
  );
  if (sinks.length === 0) {
    return (
      <>
        {add}
        <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="security-export-empty">
          {t('pages.admin.securityExport.empty', 'No export sink is configured: no event leaves the deployment.')}
        </Typography>
      </>
    );
  }
  return (
    <>
      {add}
      <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0 }} data-testid="security-export-sinks">
        {sinks.map((sink) => (
          <SecurityExportSink
            key={sink.id}
            sink={sink}
            signalsOff={signalsOff(sink)}
            actions={<AdminSinkRowActions sink={sink} sinks={sinks} />}
          />
        ))}
      </Box>
    </>
  );
}

function Sinks(): ReactNode {
  const sinks = useExportSinks();
  if (sinks.isPending) return <LinearProgress />;
  if (isRefusal(sinks.error)) {
    return (
      <Alert severity="info" data-testid="security-export-refused">
        {t(
          'pages.admin.securityExport.refused',
          'Reading the export sinks needs the security.export.manage permission, which your roles do not include.',
        )}
      </Alert>
    );
  }
  if (sinks.isError) {
    return (
      <Alert
        severity="error"
        data-testid="security-export-error"
        action={
          <Button color="inherit" size="small" onClick={() => void sinks.refetch()}>
            {t('pages.admin.securitySignals.retry', 'Retry')}
          </Button>
        }
      >
        {t('pages.admin.securityExport.error', 'The export sinks could not be read.')}
      </Alert>
    );
  }
  return <SinkList sinks={sinks.data} />;
}

export function AdminSecurityExport(): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="security-export">
      <SecurityPanel title={t('pages.admin.securityExport.title', 'Export sinks')} testId="security-export-panel">
        <Sinks />
      </SecurityPanel>
    </Box>
  );
}
