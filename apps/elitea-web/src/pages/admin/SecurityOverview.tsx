/**
 * Console › Security signals › Overview (ADR-0058 decision 9, E5.3, issue
 * 2405): the index tab of the Security signals item. How many signals, of
 * what kind and where (`GET /console/security_signals/aggregates`, the 24
 * hours before now), and what is wrong with the setup itself (the posture
 * card, `./SecurityPostureCard`), and what the clients reported (the
 * Client health card of E9.12, `./ClientHealthCard`).
 *
 * While the signal store is off (`main.securitySignals.enabled: false`, the
 * posture entry `store_disabled`, issue 3317) a banner says that only
 * floor-type signals are recorded, so the counts read low.
 *
 * A false positive is excluded from the counts by the route (E5.5a); the
 * page renders what the route returns. A failed read says so with a retry,
 * never as "no signals".
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';

import { t } from '@/shared/i18n';

import { useSecuritySignalAggregates, useSecuritySignalPosture } from './api/adminSecuritySignalsApi';
import { ClientHealthCard } from './ClientHealthCard';
import { SecurityPostureCard } from './SecurityPostureCard';
import { SecuritySignalsChart } from './SecuritySignalsChart';
import { SecurityCounts, SecurityTopLists } from './SecurityTopLists';

/** The banner of a switched-off store, from the posture entry of issue 3317. */
function StoreDisabledBanner(): ReactNode {
  const posture = useSecuritySignalPosture();
  if (!(posture.data ?? []).some((entry) => entry.reason === 'store_disabled')) return null;
  return (
    <Alert severity="warning" data-testid="security-store-disabled">
      {t(
        'pages.admin.securitySignals.storeDisabled',
        'The signal store is off: only floor-type signals are recorded. The counts, rules and notifications of every other signal type are empty.',
      )}
    </Alert>
  );
}

function Counts(): ReactNode {
  const aggregates = useSecuritySignalAggregates();
  if (aggregates.isPending) return <LinearProgress />;
  if (aggregates.isError) {
    return (
      <Alert
        severity="error"
        data-testid="security-counts-error"
        action={
          <Button color="inherit" size="small" onClick={() => void aggregates.refetch()}>
            {t('pages.admin.securitySignals.retry', 'Retry')}
          </Button>
        }
      >
        {t('pages.admin.securitySignals.counts.error', 'The signal counts could not be read.')}
      </Alert>
    );
  }
  return (
    <>
      <SecurityCounts aggregates={aggregates.data} />
      <SecuritySignalsChart aggregates={aggregates.data} />
      <SecurityTopLists aggregates={aggregates.data} />
    </>
  );
}

export function AdminSecurityOverview(): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="security-overview">
      <StoreDisabledBanner />
      <Counts />
      <SecurityPostureCard />
      <ClientHealthCard />
    </Box>
  );
}
