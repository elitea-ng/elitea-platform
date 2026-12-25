/**
 * Admin › Security signals › Responses (ADR-0058 decision 5, E5.14c, issue
 * 2677), at `/security/signals/responses`: the throttles and approval
 * escalations a rule or an operator started, active first, then those that
 * ended in the last seven days, with End now on an active one.
 *
 * A response names its person by the subject surrogate only; this page
 * never resolves it. Ending needs the review action
 * (`security_signals_review`); a caller without it sees the list only. The
 * server is the gate. A failed read says so with a retry, never as "no
 * responses".
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';
import { ShortIds } from '@/shared/ui/IdText';

import { adminWritableWhen } from './adminWriteAccess';
import {
  useEndSecuritySignalResponse,
  useSecuritySignalResponses,
  type SecuritySignalResponse,
} from './api/securitySignalResponsesApi';
import { endedByLabel, responseKindLabel } from './securityResponsesCopy';
import { reviewGate, useSignalActions } from './securitySignalAccess';
import { signalTime } from './securitySignalLabels';

interface EndProps {
  readonly response: SecuritySignalResponse;
  readonly writable: boolean;
  readonly onEnd: (id: string) => void;
  readonly busy: boolean;
}

function EndCell({ response, writable, onEnd, busy }: EndProps): ReactNode {
  if (response.state !== 'active' || !writable) return null;
  return (
    <Button size="small" variant="secondary" disabled={busy} data-testid={`security-response-end-${response.id}`} onClick={() => onEnd(response.id)}>
      {t('pages.admin.securityResponses.end', 'End now')}
    </Button>
  );
}

function StateCell({ response }: { readonly response: SecuritySignalResponse }): ReactNode {
  const active = response.state === 'active';
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
      <Chip size="small" variant={active ? 'filled' : 'outlined'} label={endedByLabel(active ? null : response.ended_by)}
        data-testid="security-response-state" data-state={response.state} />
      {response.end_failures > 0 ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t('pages.admin.securityResponses.retrying', 'Ending, retried every 30 s')}
        </Typography>
      ) : null}
    </Box>
  );
}

function columns(end: Omit<EndProps, 'response'>): readonly GridTableColumn<SecuritySignalResponse>[] {
  return [
    { field: 'kind', label: t('pages.admin.securityResponses.column.kind', 'Response'), width: '1.6fr', render: (r) => responseKindLabel(r.kind) },
    {
      field: 'subject',
      label: t('pages.admin.securityResponses.column.subject', 'Person (pseudonym)'),
      width: '2fr',
      render: (r) => <Box component="span" sx={{ overflowWrap: 'anywhere' }}>{r.subject ?? t('pages.admin.securityResponses.erased', 'Erased')}</Box>,
    },
    {
      field: 'cause',
      label: t('pages.admin.securityResponses.column.cause', 'Started by'),
      width: '1.6fr',
      render: (r) => (r.cause === 'manual' ? t('pages.admin.securityResponses.cause.manual', 'An operator') : r.rule_id ?? ''),
    },
    {
      field: 'limit',
      label: t('pages.admin.securityResponses.column.limit', 'Limit'),
      width: '7rem',
      render: (r) => (r.requests_per_min === null ? '' : t('pages.admin.securityResponses.perMinute', '{{count}} / min', { count: r.requests_per_min })),
    },
    { field: 'started', label: t('pages.admin.securityResponses.column.started', 'Started'), width: '10rem', render: (r) => <span data-testid="security-response-time">{signalTime(r.started_at)}</span> },
    {
      field: 'ends',
      label: t('pages.admin.securityResponses.column.ends', 'Ends'),
      width: '10rem',
      render: (r) => <span data-testid="security-response-time">{signalTime(r.ended_at ?? r.expires_at)}</span>,
    },
    { field: 'state', label: t('pages.admin.securityResponses.column.state', 'State'), width: '10rem', render: (r) => <StateCell response={r} /> },
    { field: 'end', label: '', width: '7rem', render: (r) => <EndCell response={r} {...end} /> },
  ];
}

export function AdminSecurityResponses(): ReactNode {
  const list = useSecuritySignalResponses();
  const writable = !reviewGate(useSignalActions()).disabled;
  const end = adminWritableWhen('security-signals', writable).guard(useEndSecuritySignalResponse());
  const [ending, setEnding] = useState<string | null>(null);
  const cols = columns({ writable, busy: end.isPending, onEnd: (id) => { setEnding(id); end.mutate(id); } });
  const template = cols.map((column) => column.width ?? '1fr').join(' ');
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, minHeight: 0 }} data-testid="security-responses">
      <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.securityResponses.intro', 'Throttles and approval escalations started by a rule or by an operator: the active ones, and those that ended in the last 7 days. Each ends by itself within a day.')}
      </Typography>
      {list.isPending ? <LinearProgress data-testid="security-responses-loading" /> : null}
      {list.isError ? (
        <Alert severity="error" data-testid="security-responses-error"
          action={<Button color="inherit" size="small" onClick={() => void list.refetch()}>{t('pages.admin.securitySignals.retry', 'Retry')}</Button>}>
          {t('pages.admin.securityResponses.error', 'The responses could not be read.')}
        </Alert>
      ) : null}
      {end.isError ? (
        <Alert severity="error" data-testid="security-response-end-error">
          <ShortIds text={serverErrorMessage(end.error, t('pages.admin.securityResponses.endError', 'Response {{id}} could not be ended.', { id: ending ?? '' }))} />
        </Alert>
      ) : null}
      {list.data?.length === 0 ? (
        <Typography variant="bodyMedium" data-testid="security-responses-empty">
          {t('pages.admin.securityResponses.empty', 'No response is active or ended in the last 7 days.')}
        </Typography>
      ) : null}
      {list.data === undefined || list.data.length === 0 ? null : (
        <Box component="section" tabIndex={0} sx={{ overflowX: 'auto' }} aria-label={t('pages.admin.securitySignals.tab.responses', 'Responses')}>
          <GridTable data-testid="security-responses-table">
            <GridTableHeader columns={cols} gridTemplateColumns={template} />
            <GridTableBody>
              {list.data.map((response) => (
                <GridTableRow key={response.id} row={response} columns={cols} gridTemplateColumns={template} data-testid={`security-response-row-${response.id}`} />
              ))}
            </GridTableBody>
          </GridTable>
        </Box>
      )}
    </Box>
  );
}
