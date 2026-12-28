/**
 * The access posture list for the Access page (ADR-0059 decision 8,
 * "Posture"; decision 6, "The console"; R2.14c, issue 2608): the checks of
 * `GET /console/access/posture`, grouped by severity, with the count of
 * failures, the finding of each check and its facts.
 *
 * Built from the contract example so it can merge before the page that
 * mounts it (R3.9c, issue 2616).
 *
 * - Only a `fail` that does not pass is a failure. The count counts those
 *   and nothing else; `warn` and `info` never add to it and never look like
 *   errors.
 * - A failed read shows an error with a retry and no list: an empty list
 *   would read as "all good" (decision 6, failure states).
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import {
  POSTURE_SEVERITIES,
  checksOfSeverity,
  severityOf,
  useAccessPosture,
  type AccessPosture,
  type PostureSeverity,
} from './api/adminAccessPostureApi';
import { postureSeverityLabel } from './accessPostureCopy';
import { AdminAccessPostureCheck } from './AdminAccessPostureCheck';

/** The `fail` checks that do not pass: the only failures. */
function postureFailureCount(posture: AccessPosture): number {
  return posture.checks.filter((check) => severityOf(check) === 'fail' && check.state !== 'pass').length;
}

function FailureCount({ count }: { readonly count: number }): ReactNode {
  return (
    <Alert severity={count > 0 ? 'error' : 'success'} data-testid="admin-access-posture-failures" data-count={count}>
      {count > 0
        ? t('pages.admin.access.posture.failures', 'Failing checks: {{count}}', { count })
        : t('pages.admin.access.posture.noFailures', 'No check fails')}
    </Alert>
  );
}

function SeverityGroup({
  posture,
  severity,
}: {
  readonly posture: AccessPosture;
  readonly severity: PostureSeverity;
}): ReactNode {
  const checks = checksOfSeverity(posture, severity);
  if (checks.length === 0) return null;
  return (
    <Box component="section" data-testid={`admin-access-posture-group-${severity}`}>
      <Typography variant="headingSmall" component="h3">
        {postureSeverityLabel(severity)}
      </Typography>
      <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0 }}>
        {checks.map((check) => (
          <AdminAccessPostureCheck key={check.id} check={check} />
        ))}
      </Box>
    </Box>
  );
}

/** The list for a known posture. */
function AdminAccessPostureList({ posture }: { readonly posture: AccessPosture }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="admin-access-posture-list">
      <FailureCount count={postureFailureCount(posture)} />
      {POSTURE_SEVERITIES.map((severity) => (
        <SeverityGroup key={severity} posture={posture} severity={severity} />
      ))}
    </Box>
  );
}

/** The access posture, read from the server: loading, error with a retry, or the list. */
export function AdminAccessPosture(): ReactNode {
  const read = useAccessPosture();
  return (
    <Box component="section" sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="admin-access-posture">
      <Typography variant="headingMedium" component="h2">
        {t('pages.admin.access.posture.title', 'Access posture')}
      </Typography>
      {read.status === 'pending' ? <LinearProgress /> : null}
      {read.status === 'error' ? (
        <Alert
          severity="error"
          data-testid="admin-access-posture-error"
          action={
            <Button color="inherit" size="small" onClick={read.retry}>
              {t('pages.admin.access.posture.retry', 'Retry')}
            </Button>
          }
        >
          {t('pages.admin.access.posture.error', 'The access posture could not be read. Nothing is known about it.')}
        </Alert>
      ) : null}
      {read.posture === undefined ? null : <AdminAccessPostureList posture={read.posture} />}
    </Box>
  );
}
