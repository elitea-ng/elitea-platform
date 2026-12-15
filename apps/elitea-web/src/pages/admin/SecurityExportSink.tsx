/**
 * One sink on the Export tab (ADR-0058 section 6, E5.10, issue 2412): its
 * name, origin, type and status; the target, the identity mode as the route
 * returns it, the last delivery, the lag and backlog (issue 3634), the dead
 * letters and the last error; the
 * banner of a sink that receives no signals and of a paused one; and the
 * actions (`./SecurityExportActions`), and the write actions the page passes
 * in (`actions`: Edit, Backfill and Delete of an administrator sink, E4.17
 * issue 2666). No secret is shown: the route returns none, only the names
 * of the set secrets.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import type { AuditExportSink } from './api/adminSecurityExportApi';
import { formatTimestamp } from './auditFormat';
import { SecurityExportActions } from './SecurityExportActions';
import {
  backlogLabel,
  deliveryOffSentence,
  errorClassLabel,
  exportStatusLabel,
  identityModeLabel,
  lagLabel,
  originLabel,
} from './securityExportCopy';
import { exportSinkStatus, type ExportSinkStatus, type SignalsOff } from './securityExportModel';

const STATUS_TONE: Record<ExportSinkStatus, StatusTone> = {
  ok: 'success',
  failing: 'warning',
  paused: 'danger',
  off: 'neutral',
};

function Fact({ label, value, testId }: { readonly label: string; readonly value: string; readonly testId: string }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
      <Typography variant="labelSmall" sx={{ color: 'role.textMuted' }}>
        {label}
      </Typography>
      <Typography variant="bodySmall" sx={{ color: 'role.text', overflowWrap: 'anywhere' }} data-testid={testId}>
        {value}
      </Typography>
    </Box>
  );
}

function lastError(sink: AuditExportSink): string {
  if (sink.last_error_class == null) return t('pages.admin.securityExport.fact.noError', 'None recorded');
  return `${errorClassLabel(sink.last_error_class)} · ${formatTimestamp(sink.last_error_at)}`;
}

function deadLetters(sink: AuditExportSink): string {
  if (sink.dead_letters_redriving === 0) return String(sink.dead_letters);
  return t('pages.admin.securityExport.fact.deadLettersRedriving', '{{count}} ({{redriving}} waiting for a re-drive)', {
    count: sink.dead_letters,
    redriving: sink.dead_letters_redriving,
  });
}

function Facts({ sink }: { readonly sink: AuditExportSink }): ReactNode {
  return (
    <Box sx={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(12rem, 1fr))', gap: 1.5 }}>
      <Fact label={t('pages.admin.securityExport.fact.target', 'Target')} value={sink.target} testId="security-export-target" />
      <Fact
        label={t('pages.admin.securityExport.fact.identity', 'Identity mode')}
        value={identityModeLabel(sink.identity_mode)}
        testId="security-export-identity"
      />
      <Fact
        label={t('pages.admin.securityExport.fact.lastDelivered', 'Last delivered')}
        value={formatTimestamp(sink.last_success_at ?? null)}
        testId="security-export-last-delivered"
      />
      <Fact label={t('pages.admin.securityExport.fact.lag', 'Lag')} value={lagLabel(sink.lag_seconds)} testId="security-export-lag" />
      <Fact
        label={t('pages.admin.securityExport.fact.backlog', 'Backlog')}
        value={backlogLabel(sink.backlog)}
        testId="security-export-backlog"
      />
      <Fact
        label={t('pages.admin.securityExport.fact.deadLetters', 'Dead letters')}
        value={deadLetters(sink)}
        testId="security-export-dead-letters"
      />
      <Fact
        label={t('pages.admin.securityExport.fact.lastError', 'Last error')}
        value={lastError(sink)}
        testId="security-export-last-error"
      />
    </Box>
  );
}

function SignalsOffBanner({ signalsOff }: { readonly signalsOff: SignalsOff }): ReactNode {
  return (
    <Alert severity="info" data-testid="security-export-signals-off" data-reason={signalsOff.reason ?? ''}>
      {t(
        'pages.admin.securityExport.signalsOff',
        'This sink receives no security signals until its signals switch is turned on: a receiver opts in to signals. Audit events are not affected.',
      )}
    </Alert>
  );
}

function PausedBanner({ sink }: { readonly sink: AuditExportSink }): ReactNode {
  return (
    <Alert severity="error" data-testid="security-export-paused">
      {t(
        'pages.admin.securityExport.paused',
        'Paused since {{since}}: {{cause}}. Its events wait and are retried; rotate the credential, then re-drive the dead letters.',
        {
          since: formatTimestamp(sink.paused_since ?? null),
          cause: errorClassLabel(sink.paused_reason ?? 'credential_refused'),
        },
      )}
    </Alert>
  );
}

export interface SecurityExportSinkProps {
  readonly sink: AuditExportSink;
  /** `null` when the sink receives signals. */
  readonly signalsOff: SignalsOff | null;
  /** The write actions of the sink (`./AdminSinkActions`). */
  readonly actions?: ReactNode;
}

export function SecurityExportSink({ sink, signalsOff, actions }: SecurityExportSinkProps): ReactNode {
  const status = exportSinkStatus(sink);
  return (
    <Box
      component="li"
      sx={{ display: 'flex', flexDirection: 'column', gap: 1, py: 1.5 }}
      data-testid={`security-export-sink-${sink.name}`}
      data-status={status}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
        <Typography variant="bodyMedium" component="h3">
          {sink.name}
        </Typography>
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {`${originLabel(sink.origin)} · ${sink.type}`}
        </Typography>
        <StatusChip tone={STATUS_TONE[status]} label={exportStatusLabel(status)} data-testid="security-export-status" />
      </Box>
      {status === 'off' ? (
        <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="security-export-delivery">
          {deliveryOffSentence(sink.delivery)}
        </Typography>
      ) : null}
      {status === 'paused' ? <PausedBanner sink={sink} /> : null}
      {signalsOff === null ? null : <SignalsOffBanner signalsOff={signalsOff} />}
      <Facts sink={sink} />
      <SecurityExportActions sink={sink} />
      {actions}
    </Box>
  );
}
