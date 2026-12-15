/**
 * The "New signals: N" bar of the signal list (ADR-0058 E5.12, issue 2414):
 * shown while new signals arrived on the live feed since the list was read,
 * and "Show" reads the list again, which puts them at the top. The list is
 * never reordered under the reader by a frame alone.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';

import { t } from '@/shared/i18n';

import { useSecuritySignalLive } from './api/securitySignalLiveApi';
import type { SecuritySignalFilters } from './api/securitySignalListApi';

/** The bar of the administration console's list only: a project view never opens the feed. */
interface SecuritySignalLiveBarProps {
  /** The filters the list was read under: only matching frames count. */
  readonly filters?: SecuritySignalFilters | undefined;
  /** When the list was last read: the count starts again. */
  readonly readAt?: number | undefined;
}

export function SecuritySignalLiveBar({ filters, readAt }: SecuritySignalLiveBarProps): ReactNode {
  const live = useSecuritySignalLive({ filters, readAt });
  if (live.fresh === 0 && !live.degraded) return null;
  return (
    <>
      {live.degraded ? (
        <Alert severity="warning" data-testid="security-signals-degraded">
          {t(
            'pages.admin.securitySignals.live.degraded',
            'Live updates are paused. This list reads again every two minutes.',
          )}
        </Alert>
      ) : null}
      {live.fresh > 0 ? (
        <Alert
          severity="info"
          data-testid="security-signals-new"
          data-count={live.fresh}
          action={
            <Button color="inherit" size="small" onClick={live.showNew} data-testid="security-signals-show-new">
              {t('pages.admin.securitySignals.live.show', 'Show')}
            </Button>
          }
        >
          {t('pages.admin.securitySignals.live.new', 'New signals: {{count}}', { count: live.fresh })}
        </Alert>
      ) : null}
    </>
  );
}
