/**
 * The two actions of one sink on the Export tab (ADR-0058 section 6, E5.10,
 * issue 2412): "Send test event" (E4.3b), which shows the receiver's answer,
 * and the dead-letter re-drive (E4.16), which says how many dead letters
 * the relay sends again. A refusal shows the server's sentence.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';

import {
  useRedriveExportSink,
  useTestExportSink,
  type AuditExportSink,
  type AuditExportSinkTestResult,
} from './api/adminSecurityExportApi';
import { useAdminConsole } from './api/adminConsoleApi';
import { adminWritableWhen, type AdminWriteAccess } from './adminWriteAccess';
import { testOutcomeLabel } from './securityExportCopy';
import { exportActionsWritable, offersRedrive } from './securityExportModel';

const TEST_SEVERITY = { delivered: 'success', refused: 'error', failed: 'error' } as const;

function TestResult({ result }: { readonly result: AuditExportSinkTestResult }): ReactNode {
  return (
    <Alert
      severity={TEST_SEVERITY[result.outcome] ?? 'info'}
      data-testid="security-export-test-result"
      data-outcome={result.outcome}
    >
      {t('pages.admin.securityExport.test.result', '{{outcome}}: the receiver answered {{status}}. {{message}}', {
        outcome: testOutcomeLabel(result.outcome),
        status: result.status === 0 ? t('pages.admin.securityExport.test.noAnswer', 'nothing') : String(result.status),
        message: result.message,
      })}
    </Alert>
  );
}

interface ActionProps {
  readonly sink: AuditExportSink;
  readonly access: AdminWriteAccess;
}

function TestAction({ sink, access }: ActionProps): ReactNode {
  const test = access.guard(useTestExportSink());
  return (
    <>
      <Button
        variant="outlined"
        size="small"
        disabled={!access.writable || test.isPending}
        onClick={() => test.mutate(sink.id)}
        data-testid="security-export-test"
      >
        {t('pages.admin.securityExport.test.action', 'Send test event')}
      </Button>
      {test.data !== undefined ? <TestResult result={test.data} /> : null}
      {test.isError ? (
        <Alert severity="error" data-testid="security-export-test-error">
          {serverErrorMessage(test.error, t('pages.admin.securityExport.test.error', 'The test event could not be sent.'))}
        </Alert>
      ) : null}
    </>
  );
}

function RedriveAction({ sink, access }: ActionProps): ReactNode {
  const redrive = access.guard(useRedriveExportSink());
  return (
    <>
      <Button
        variant="outlined"
        size="small"
        disabled={!access.writable || redrive.isPending}
        onClick={() => redrive.mutate(sink.id)}
        data-testid="security-export-redrive"
      >
        {t('pages.admin.securityExport.redrive.action', 'Re-drive dead letters')}
      </Button>
      {redrive.data !== undefined ? (
        <Alert severity="success" data-testid="security-export-redrive-result">
          {t(
            'pages.admin.securityExport.redrive.result',
            '{{marked}} dead letters are sent again at the next pass; {{unserved}} wait for their stream to be exported.',
            { marked: redrive.data.marked, unserved: redrive.data.unserved },
          )}
        </Alert>
      ) : null}
      {redrive.isError ? (
        <Alert severity="error" data-testid="security-export-redrive-error">
          {serverErrorMessage(
            redrive.error,
            t('pages.admin.securityExport.redrive.error', 'The re-drive could not be requested.'),
          )}
        </Alert>
      ) : null}
    </>
  );
}

export function SecurityExportActions({ sink }: { readonly sink: AuditExportSink }): ReactNode {
  const access = adminWritableWhen('security-signals', exportActionsWritable(useAdminConsole()));
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1, alignItems: 'flex-start' }}>
      <TestAction sink={sink} access={access} />
      {offersRedrive(sink) ? <RedriveAction sink={sink} access={access} /> : null}
    </Box>
  );
}
