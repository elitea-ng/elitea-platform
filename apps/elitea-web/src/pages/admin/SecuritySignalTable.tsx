/**
 * The table of Console › Security signals › Signals (E5.4a, issue 2406): the
 * columns a triager needs, newest first. An actor is shown in the Source
 * column only when its role is `subject`; an `affected` actor (its run met
 * the thing) is shown under Affected and never as the source
 * (`./securitySignalLabels`). A row opens the detail drawer on a click, or
 * on Enter or Space when it has focus.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { ProjectRef } from './ProjectRef';
import type { SecuritySignalSummary } from './api/securitySignalListApi';
import {
  actorPlacement,
  actorText,
  confidenceLabel,
  severityLabel,
  signalAboutLabels,
  signalTime,
  triageLabel,
} from './securitySignalLabels';

const NONE = '—';

/** The labels a list row can know: the list carries no provenance; the role is the column. */
function rowLabels(signal: SecuritySignalSummary) {
  return signalAboutLabels({ type: signal.type, origin: signal.origin, actorRole: signal.actor.role }).filter(
    (label) => label.key !== 'source' && label.key !== 'affected',
  );
}

function SignalCell({ signal }: { readonly signal: SecuritySignalSummary }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
      <Typography
        variant="bodyMedium"
        component="span"
        sx={{ overflowWrap: 'anywhere' }}
        data-testid={`security-signal-open-${signal.signal_id}`}
      >
        {signal.type}
      </Typography>
      {rowLabels(signal).map((label) => (
        <Typography
          key={label.key}
          variant="bodySmall"
          component="span"
          sx={{ color: 'role.textMuted' }}
          data-testid={`security-signal-label-${label.key}`}
        >
          {label.text}
        </Typography>
      ))}
    </Box>
  );
}

/**
 * The actor in its column. An actor of a role this build does not know is
 * shown in the Source column with its role named (the row's role label), so
 * the list never hides an actor; an `affected` actor is never there.
 */
function actorIn(column: 'source' | 'affected') {
  return (signal: SecuritySignalSummary): ReactNode => {
    const placement = actorPlacement(signal.actor.role);
    const here = placement === column || (column === 'source' && placement === 'other');
    return <span data-testid={`security-signal-${column}`}>{here ? actorText(signal.actor) : NONE}</span>;
  };
}

/** The triage state as a chip: a new signal stands out, a settled one is quiet. */
function TriageChip({ state }: { readonly state: string }): ReactNode {
  return (
    <span data-testid="security-signal-triage-chip" data-state={state}>
      <StatusChip variant="chip" tone={state === 'new' ? 'warning' : 'neutral'} label={triageLabel(state)} />
    </span>
  );
}

function columns(named: boolean): GridTableColumn<SecuritySignalSummary>[] {
  return [
    {
      field: 'time',
      label: t('pages.admin.securitySignals.column.when', 'When'),
      width: '10rem',
      render: (s) => signalTime(s.time),
    },
    {
      field: 'signal',
      label: t('pages.admin.securitySignals.column.signal', 'Signal'),
      width: '2fr',
      render: (s) => <SignalCell signal={s} />,
    },
    {
      field: 'severity',
      label: t('pages.admin.securitySignals.column.severity', 'Severity'),
      width: '6rem',
      render: (s) => severityLabel(s.severity),
    },
    {
      field: 'confidence',
      label: t('pages.admin.securitySignals.column.confidence', 'Confidence'),
      width: '7rem',
      hideBelow: 800,
      render: (s) => confidenceLabel(s.confidence),
    },
    {
      field: 'project',
      label: t('pages.admin.securitySignals.column.project', 'Project'),
      width: '7rem',
      hideBelow: 900,
      render: (s) => <ProjectRef projectId={s.project_id} named={named} />,
    },
    {
      field: 'source',
      label: t('pages.admin.securitySignals.column.source', 'Source'),
      width: '1.5fr',
      hideBelow: 1100,
      render: actorIn('source'),
    },
    {
      field: 'affected',
      label: t('pages.admin.securitySignals.column.affected', 'Affected'),
      width: '1.5fr',
      hideBelow: 1000,
      render: actorIn('affected'),
    },
    {
      field: 'triage',
      label: t('pages.admin.securitySignals.column.triage', 'Triage'),
      width: '8rem',
      render: (s) => <TriageChip state={s.triage_state} />,
    },
  ];
}

export interface SecuritySignalTableProps {
  readonly signals: readonly SecuritySignalSummary[];
  readonly onOpen: (signalId: string) => void;
  /** False in the project view: project names come from an admin route it must not read. */
  readonly named?: boolean;
}

export function SecuritySignalTable({ signals, onOpen, named = true }: SecuritySignalTableProps): ReactNode {
  return (
    <DataTable
      label={t('pages.admin.securitySignals.tab.signals', 'Signals')}
      columns={columns(named)}
      rows={signals}
      getRowKey={(signal) => signal.signal_id}
      getRowTestId={(signal) => `security-signal-row-${signal.signal_id}`}
      onRowClick={(signal) => onOpen(signal.signal_id)}
      data-testid="security-signals-table"
    />
  );
}
