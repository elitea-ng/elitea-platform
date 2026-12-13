/**
 * The filterable, paged list of security signals and its detail drawer
 * (ADR-0058 decision 9, E5.4a, issue 2406). The admin console's Signals tab
 * renders it for every project; the project view (E5.11, issue 2413) renders
 * it with `projectId` set, and then only the project routes are read and the
 * project filter is not shown.
 *
 * Which signal is open is the caller's (`selectedId`, `onSelect`): the
 * console keeps it in its route, a settings page may keep it in state.
 *
 * A failed read says so with a retry, never as "no signals". The list pages
 * by cursor: "Load older signals" reads the next page and keeps the rows
 * already read.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { useDebounce } from '@/shared/lib/useDebounce';

import {
  NO_SECURITY_SIGNAL_FILTERS,
  reversedRange,
  useSecuritySignalList,
  type SecuritySignalFilters,
} from './api/securitySignalListApi';
import { SecuritySignalDrawer } from './SecuritySignalDrawer';
import { SecuritySignalFilterBar, securitySignalsFiltered } from './SecuritySignalFilters';
import { SecuritySignalTable } from './SecuritySignalTable';

/** How long a typed filter waits before the list is read again. */
const FILTER_DEBOUNCE_MS = 300;

type List = ReturnType<typeof useSecuritySignalList>;

export interface SecuritySignalListProps {
  /** Only this project's signals, through the project routes. */
  readonly projectId?: number | undefined;
  /** The signal open in the drawer, or null. */
  readonly selectedId: string | null;
  readonly onSelect: (signalId: string | null) => void;
}

function LoadFailure({ onRetry }: { readonly onRetry: () => void }): ReactNode {
  return (
    <Alert
      severity="error"
      data-testid="security-signals-error"
      action={
        <Button color="inherit" size="small" onClick={onRetry}>
          {t('pages.admin.securitySignals.retry', 'Retry')}
        </Button>
      }
    >
      {t('pages.admin.securitySignals.list.error', 'The signals could not be read.')}
    </Alert>
  );
}

function MoreSignals({ list, shown }: { readonly list: List; readonly shown: number }): ReactNode {
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: 2, flexShrink: 0 }}>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-signals-count" data-count={shown}>
        {t('pages.admin.securitySignals.list.shown', '{{count}} signals shown', { count: shown })}
      </Typography>
      {list.hasNextPage ? (
        <Button
          size="small"
          variant="secondary"
          disabled={list.isFetchingNextPage}
          onClick={() => void list.fetchNextPage()}
          data-testid="security-signals-more"
        >
          {t('pages.admin.securitySignals.list.more', 'Load older signals')}
        </Button>
      ) : null}
    </Box>
  );
}

interface ResultsProps {
  readonly list: List;
  readonly filtered: boolean;
  readonly onOpen: (signalId: string) => void;
}

function Results({ list, filtered, onOpen }: ResultsProps): ReactNode {
  if (list.isPending) return <LinearProgress data-testid="security-signals-loading" />;
  if (list.data === undefined) return <LoadFailure onRetry={() => void list.refetch()} />;
  const signals = list.data.pages.flatMap((page) => page.signals);
  if (signals.length === 0) {
    return (
      <Typography variant="bodyMedium" data-testid="security-signals-empty">
        {filtered
          ? t('pages.admin.securitySignals.list.empty', 'No signal matches these filters.')
          : t('pages.admin.securitySignals.list.none', 'No signal is recorded yet.')}
      </Typography>
    );
  }
  return (
    <>
      <SecuritySignalTable signals={signals} onOpen={onOpen} />
      {list.isFetchNextPageError ? <LoadFailure onRetry={() => void list.fetchNextPage()} /> : null}
      <MoreSignals list={list} shown={signals.length} />
    </>
  );
}

export function SecuritySignalList({ projectId, selectedId, onSelect }: SecuritySignalListProps): ReactNode {
  const [filters, setFilters] = useState<SecuritySignalFilters>(NO_SECURITY_SIGNAL_FILTERS);
  const applied = useDebounce(filters, FILTER_DEBOUNCE_MS);
  const list = useSecuritySignalList(applied, projectId);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5, minHeight: 0 }} data-testid="security-signals-list">
      <SecuritySignalFilterBar filters={filters} onChange={setFilters} fixedProject={projectId !== undefined} />
      {reversedRange(filters) ? (
        <Alert severity="warning" data-testid="security-signals-reversed">
          {t('pages.admin.securitySignals.list.reversed', 'The range ends before it starts.')}
        </Alert>
      ) : (
        <Results list={list} filtered={securitySignalsFiltered(applied)} onOpen={onSelect} />
      )}
      <SecuritySignalDrawer signalId={selectedId} projectId={projectId} onOpen={onSelect} onClose={() => onSelect(null)} />
    </Box>
  );
}
