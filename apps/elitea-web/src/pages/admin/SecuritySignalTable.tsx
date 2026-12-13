/**
 * The table of Admin › Security signals › Signals (E5.4a, issue 2406): the
 * columns a triager needs, newest first. An actor is shown in the Source
 * column only when its role is `subject`; an `affected` actor (its run met
 * the thing) is shown under Affected and never as the source
 * (`./securitySignalLabels`). The signal's type opens the detail drawer, and
 * so does a click anywhere on the row.
 */
import type { MouseEvent, ReactNode } from 'react';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { SecuritySignalSummary } from './api/securitySignalListApi';
import {
  actorPlacement,
  actorText,
  confidenceLabel,
  severityLabel,
  signalAboutLabels,
  signalProjectLabel,
  signalTime,
  triageLabel,
} from './securitySignalLabels';

const NONE = '—';

/** The labels a list row can know: the list carries no provenance. */
function rowLabels(signal: SecuritySignalSummary) {
  return signalAboutLabels({ type: signal.type, origin: signal.origin, actorRole: signal.actor.role }).filter(
    (label) => label.key !== 'source' && label.key !== 'affected',
  );
}

interface RowProps {
  readonly signal: SecuritySignalSummary;
  readonly onOpen: (signalId: string) => void;
}

function SignalRow({ signal, onOpen }: RowProps): ReactNode {
  const placement = actorPlacement(signal.actor.role);
  const actor = actorText(signal.actor);
  return (
    <TableRow
      hover
      onClick={() => onOpen(signal.signal_id)}
      sx={{ cursor: 'pointer', verticalAlign: 'top' }}
      data-testid={`security-signal-row-${signal.signal_id}`}
      data-actor-role={signal.actor.role}
    >
      <TableCell>{signalTime(signal.time)}</TableCell>
      <TableCell>
        <Link
          component="button"
          type="button"
          variant="bodyMedium"
          onClick={(event: MouseEvent) => {
            event.stopPropagation();
            onOpen(signal.signal_id);
          }}
          sx={{ textAlign: 'start' }}
          data-testid={`security-signal-open-${signal.signal_id}`}
        >
          {signal.type}
        </Link>
        {rowLabels(signal).map((label) => (
          <Typography
            key={label.key}
            variant="bodySmall"
            component="div"
            sx={{ color: 'role.textMuted' }}
            data-testid={`security-signal-label-${label.key}`}
          >
            {label.text}
          </Typography>
        ))}
      </TableCell>
      <TableCell>{severityLabel(signal.severity)}</TableCell>
      <TableCell>{confidenceLabel(signal.confidence)}</TableCell>
      <TableCell>{signalProjectLabel(signal.project_id)}</TableCell>
      <TableCell data-testid="security-signal-source">{placement === 'source' ? actor : NONE}</TableCell>
      <TableCell data-testid="security-signal-affected">{placement === 'affected' ? actor : NONE}</TableCell>
      <TableCell>{triageLabel(signal.triage_state)}</TableCell>
    </TableRow>
  );
}

export interface SecuritySignalTableProps {
  readonly signals: readonly SecuritySignalSummary[];
  readonly onOpen: (signalId: string) => void;
}

export function SecuritySignalTable({ signals, onOpen }: SecuritySignalTableProps): ReactNode {
  return (
    <Box sx={{ overflowX: 'auto', flexShrink: 0 }}>
      <Table size="small" aria-label={t('pages.admin.securitySignals.tab.signals', 'Signals')} data-testid="security-signals-table">
        <TableHead>
          <TableRow>
            <TableCell>{t('pages.admin.securitySignals.column.when', 'When')}</TableCell>
            <TableCell>{t('pages.admin.securitySignals.column.signal', 'Signal')}</TableCell>
            <TableCell>{t('pages.admin.securitySignals.column.severity', 'Severity')}</TableCell>
            <TableCell>{t('pages.admin.securitySignals.column.confidence', 'Confidence')}</TableCell>
            <TableCell>{t('pages.admin.securitySignals.column.project', 'Project')}</TableCell>
            <TableCell>{t('pages.admin.securitySignals.column.source', 'Source')}</TableCell>
            <TableCell>{t('pages.admin.securitySignals.column.affected', 'Affected')}</TableCell>
            <TableCell>{t('pages.admin.securitySignals.column.triage', 'Triage')}</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {signals.map((signal) => (
            <SignalRow key={signal.signal_id} signal={signal} onOpen={onOpen} />
          ))}
        </TableBody>
      </Table>
    </Box>
  );
}
