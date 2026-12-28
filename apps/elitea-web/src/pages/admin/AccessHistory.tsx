/**
 * Console › Security › Access history (ADR-0059 decision 8, "Reading it", and
 * decision 4; R3.17, issue 2621).
 *
 * Role changes, break-glass elevations and writes by a central permission in
 * one list, newest first, from `GET /console/access/history`. The security
 * auditor reads it through `access.roles.view`. The page writes nothing, so it
 * has no view-only notice: there is no control a role could unlock.
 *
 * A failed read says so and offers a retry; it is never shown as an empty
 * history.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AccessHistoryFilterBar, accessHistoryFiltered } from './AccessHistoryFilters';
import { useItemTabs } from './AdminItemTabs';
import { AccessHistoryTable } from './AccessHistoryTable';
import { accessHistoryPeople, accessHistoryRow, type AccessHistoryRow } from './accessHistoryRows';
import {
  NO_ACCESS_HISTORY_FILTERS,
  reversedPeriod,
  useAccessHistory,
  useAccessHistoryHolders,
  type AccessHistoryFilters,
  type AccessHistoryPerson,
} from './api/adminAccessHistoryApi';

type History = ReturnType<typeof useAccessHistory>;

function LoadFailure({ onRetry }: { readonly onRetry: () => void }): ReactNode {
  return (
    <Alert
      severity="error"
      data-testid="access-history-error"
      action={
        <Button color="inherit" size="small" onClick={onRetry}>
          {t('pages.admin.accessHistory.retry', 'Retry')}
        </Button>
      }
    >
      {t('pages.admin.accessHistory.error', 'The access history could not be read.')}
    </Alert>
  );
}

interface ResultsProps {
  readonly history: History;
  readonly rows: readonly AccessHistoryRow[];
  /** A filter narrows the history: an empty answer is then about the filters. */
  readonly filtered: boolean;
  readonly onPick: (person: AccessHistoryPerson) => void;
}

/** Below the list: how much of it is shown, and the way to the older entries. */
function MoreEntries({ history, shown }: { readonly history: History; readonly shown: number }): ReactNode {
  const total = history.data?.pages.at(-1)?.total ?? shown;
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: 2, flexShrink: 0 }}>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="access-history-count">
        {t('pages.admin.accessHistory.shown', '{{shown}} of {{total}} entries', { shown, total })}
      </Typography>
      {history.hasNextPage ? (
        <Button
          size="small"
          variant="secondary"
          disabled={history.isFetchingNextPage}
          onClick={() => void history.fetchNextPage()}
          data-testid="access-history-more"
        >
          {t('pages.admin.accessHistory.more', 'Load older entries')}
        </Button>
      ) : null}
    </Box>
  );
}

function Results({ history, rows, filtered, onPick }: ResultsProps): ReactNode {
  if (history.isPending) return <LinearProgress data-testid="access-history-loading" />;
  if (history.data === undefined) return <LoadFailure onRetry={() => void history.refetch()} />;
  if (rows.length === 0) {
    return (
      <Typography variant="bodyMedium" data-testid="access-history-empty">
        {filtered
          ? t('pages.admin.accessHistory.empty', 'No entry matches these filters.')
          : t('pages.admin.accessHistory.none', 'The history holds no entry yet.')}
      </Typography>
    );
  }
  return (
    <>
      <AccessHistoryTable rows={rows} onPick={onPick} />
      {/* An older page that failed: the entries already read stay. */}
      {history.isFetchNextPageError ? <LoadFailure onRetry={() => void history.fetchNextPage()} /> : null}
      <MoreEntries history={history} shown={rows.length} />
    </>
  );
}

export function AdminAccessHistory(): ReactNode {
  const itemTabs = useItemTabs();
  const [filters, setFilters] = useState<AccessHistoryFilters>(NO_ACCESS_HISTORY_FILTERS);
  // The person picked stays a choice while their entries load, or when they have none.
  const [picked, setPicked] = useState<AccessHistoryPerson | null>(null);
  const history = useAccessHistory(filters);
  const holders = useAccessHistoryHolders();
  const rows = (history.data?.pages ?? []).flatMap((page) => page.rows.map(accessHistoryRow));
  const people = accessHistoryPeople(picked, holders, rows);

  const change = (next: AccessHistoryFilters): void => {
    setPicked(people.find((person) => String(person.id) === next.person) ?? null);
    setFilters(next);
  };
  const pick = (person: AccessHistoryPerson): void => {
    setPicked(person);
    setFilters({ ...filters, person: String(person.id) });
  };

  return (
    <DrawerPage sx={{ px: 3, py: 2, gap: 1.5 }} data-testid="admin-access-history-page">
      <Typography variant="headingLarge" component="h1" sx={{ margin: 0 }}>
        {t('pages.admin.accessHistory.title', 'Access history')}
      </Typography>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t(
          'pages.admin.accessHistory.subtitle',
          'Changes of administration roles, break-glass elevations and writes by a central permission into projects, newest first.',
        )}
      </Typography>

      {itemTabs}
      <AccessHistoryFilterBar filters={filters} people={people} onChange={change} />
      {reversedPeriod(filters) ? (
        <Alert severity="warning" data-testid="access-history-reversed">
          {t('pages.admin.accessHistory.reversed', 'The period ends before it starts.')}
        </Alert>
      ) : (
        <Results history={history} rows={rows} filtered={accessHistoryFiltered(filters)} onPick={pick} />
      )}
    </DrawerPage>
  );
}
