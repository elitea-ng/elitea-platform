/**
 * The posture card of the Security signals overview (ADR-0058 decision 9,
 * E5.3, issue 2405): what is wrong with the setup itself.
 *
 * - The signal entries are `GET /console/security_signals/posture` (E5.18),
 *   one row per entry, most severe first, the server's order within a
 *   severity. Each row shows the title of its reason, the severity as an
 *   icon and a word, the server's sentence and its labels.
 * - The access entries are the checks of `GET /console/access/posture`
 *   (ADR-0059 R2.14) that need attention, read only for a holder of
 *   `access_read` (`useSecurityAccessPosture`). A caller without it, and a
 *   server without the route (404), see the card without them and no error;
 *   another failure says in one line that they could not be read.
 * - A failed signal read shows an error with a retry, never an empty card:
 *   an empty list reads as "all good".
 */
import type { ReactNode } from 'react';

import ErrorOutlineIcon from '@mui/icons-material/ErrorOutlineOutlined';
import InfoOutlinedIcon from '@mui/icons-material/InfoOutlined';
import WarningAmberIcon from '@mui/icons-material/WarningAmberOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import { AdminAccessPostureCheck } from './AdminAccessPostureCheck';
import type { AccessPostureCheck } from './api/adminAccessPostureApi';
import {
  useSecurityAccessPosture,
  useSecuritySignalPosture,
  type SecuritySignalPostureEntry,
} from './api/adminSecuritySignalsApi';
import {
  SIGNAL_POSTURE_SEVERITIES,
  postureReasonTitle,
  signalPostureSeverity,
  signalPostureSeverityLabel,
  type SignalPostureSeverity,
} from './securityPostureCopy';
import { SecurityPanel } from './SecurityPanel';

const SEVERITY_TONE: Record<SignalPostureSeverity, StatusTone> = { fail: 'danger', warn: 'warning', info: 'info' };

function severityIcon(severity: SignalPostureSeverity): ReactNode {
  switch (severity) {
    case 'fail':
      return <ErrorOutlineIcon fontSize="inherit" />;
    case 'warn':
      return <WarningAmberIcon fontSize="inherit" />;
    case 'info':
    default:
      return <InfoOutlinedIcon fontSize="inherit" />;
  }
}

/** The entries, most severe first; the server's order within a severity. */
export function orderedPostureEntries(entries: readonly SecuritySignalPostureEntry[]): SecuritySignalPostureEntry[] {
  const rank = (entry: SecuritySignalPostureEntry): number =>
    SIGNAL_POSTURE_SEVERITIES.indexOf(signalPostureSeverity(entry.severity));
  return entries.map((entry, index) => ({ entry, index })).sort((a, b) => rank(a.entry) - rank(b.entry) || a.index - b.index).map(({ entry }) => entry);
}

function PostureEntry({ entry }: { readonly entry: SecuritySignalPostureEntry }): ReactNode {
  const severity = signalPostureSeverity(entry.severity);
  return (
    <Box
      component="li"
      sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, py: 1 }}
      data-testid={`security-posture-entry-${entry.id}`}
      data-reason={entry.reason}
      data-severity={severity}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
        <StatusChip
          tone={SEVERITY_TONE[severity]}
          icon={severityIcon(severity)}
          label={signalPostureSeverityLabel(severity)}
        />
        <Typography variant="bodyMedium" component="div">
          {postureReasonTitle(entry.reason) ?? entry.reason}
        </Typography>
      </Box>
      <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="security-posture-message">
        {entry.message}
      </Typography>
      {entry.labels.length > 0 ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-posture-labels">
          {entry.labels.join(' · ')}
        </Typography>
      ) : null}
    </Box>
  );
}

/** The access checks that need attention, when they were read. */
function AccessEntries({ checks }: { readonly checks: readonly AccessPostureCheck[] }): ReactNode {
  const attention = checks.filter((check) => check.state !== 'pass');
  if (attention.length === 0) return null;
  return (
    <Box component="section" data-testid="security-posture-access">
      <Typography variant="headingSmall" component="h3">
        {t('pages.admin.securitySignals.posture.access', 'Access')}
      </Typography>
      <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0 }}>
        {attention.map((check) => (
          <AdminAccessPostureCheck key={check.id} check={check} />
        ))}
      </Box>
    </Box>
  );
}

function SignalEntries({ entries }: { readonly entries: readonly SecuritySignalPostureEntry[] }): ReactNode {
  if (entries.length === 0) {
    return (
      <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="security-posture-empty">
        {t('pages.admin.securitySignals.posture.empty', 'No source reports a weakness.')}
      </Typography>
    );
  }
  return (
    <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0 }} data-testid="security-posture-entries">
      {orderedPostureEntries(entries).map((entry) => (
        <PostureEntry key={entry.id} entry={entry} />
      ))}
    </Box>
  );
}

export function SecurityPostureCard(): ReactNode {
  const signals = useSecuritySignalPosture();
  const access = useSecurityAccessPosture();
  return (
    <SecurityPanel title={t('pages.admin.securitySignals.posture.title', 'Posture')} testId="security-posture-card">
      {signals.isPending ? <LinearProgress /> : null}
      {signals.isError ? (
        <Alert
          severity="error"
          data-testid="security-posture-error"
          action={
            <Button color="inherit" size="small" onClick={() => void signals.refetch()}>
              {t('pages.admin.securitySignals.retry', 'Retry')}
            </Button>
          }
        >
          {t('pages.admin.securitySignals.posture.error', 'The posture could not be read. Nothing is known about it.')}
        </Alert>
      ) : null}
      {signals.data === undefined ? null : <SignalEntries entries={signals.data} />}
      {access.posture === undefined ? null : <AccessEntries checks={access.posture.checks} />}
      {access.status === 'error' ? (
        <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="security-posture-access-error">
          {t('pages.admin.securitySignals.posture.accessError', 'The access entries could not be read.')}
        </Typography>
      ) : null}
    </SecurityPanel>
  );
}
