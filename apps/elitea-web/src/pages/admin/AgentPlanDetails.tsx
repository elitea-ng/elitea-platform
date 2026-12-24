/**
 * What an agent's plan does (ADR-0064 section 5, issue 3821): its facts, its
 * steps with their danger, and the server's own comparison of now and after. No
 * text of the agent is shown as a fact: the client is named as the one that made
 * the plan.
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { AgentPlan, AgentPlanChange } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import {
  planNotice,
  planStateLabel,
  planStateTone,
  stepMarks,
  stepStatusLabel,
  stepStatusTone,
} from './agentPlanCopy';
import { formatTimestamp } from './auditFormat';

function Fact({ label, value, testId }: { readonly label: string; readonly value: string; readonly testId?: string }) {
  return (
    <Box sx={{ minWidth: 0 }}>
      <Typography variant="bodySmall" color="role.text" component="p">
        {label}
      </Typography>
      <Typography variant="bodyMedium" component="p" sx={{ overflowWrap: 'anywhere' }} data-testid={testId}>
        {value}
      </Typography>
    </Box>
  );
}

/** Unknown is said, never shown as zero. */
function reached(count: number | null): string {
  return count === null ? t('pages.admin.agentPlan.unknown', 'unknown') : String(count);
}

function noticeSeverity(plan: AgentPlan): 'error' | 'warning' | 'info' | 'success' {
  if (plan.state === 'applied') return 'success';
  if (plan.state === 'failed' || plan.state === 'partially_applied') return 'error';
  if (plan.decision !== 'none' || plan.state === 'pending_slots') return 'warning';
  return 'info';
}

export function AgentPlanSummary({ plan }: { readonly plan: AgentPlan }) {
  return (
    <Paper variant="outlined" sx={{ padding: 2 }} data-testid="agent-plan-summary">
      <Stack spacing={2}>
        <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }}>
          <Typography variant="headingSmall" component="h2" sx={{ overflowWrap: 'anywhere' }}>
            {plan.summary}
          </Typography>
          <StatusChip
            variant="chip"
            tone={planStateTone(plan.state)}
            label={planStateLabel(plan.state)}
            data-testid="agent-plan-state"
          />
        </Box>
        <Alert severity={noticeSeverity(plan)} data-testid="agent-plan-notice">
          {planNotice(plan)}
        </Alert>
        <Box sx={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(12rem, 1fr))', gap: 1.5 }}>
          {plan.target === '' ? null : (
            <Fact label={t('pages.admin.agentPlan.target', 'What it changes')} value={plan.target} testId="agent-plan-target" />
          )}
          <Fact label={t('pages.admin.agentPlan.client', 'Made by the client')} value={plan.client} />
          <Fact label={t('pages.admin.agentPlan.people', 'People reached')} value={reached(plan.people)} testId="agent-plan-people" />
          <Fact label={t('pages.admin.agentPlan.projects', 'Projects reached')} value={reached(plan.projects)} testId="agent-plan-projects" />
          <Fact label={t('pages.admin.agentPlan.created', 'Made')} value={formatTimestamp(plan.created_at)} />
          {plan.closed_at === null ? (
            <Fact label={t('pages.admin.agentPlan.expires', 'Expires')} value={formatTimestamp(plan.expires_at)} />
          ) : (
            <Fact label={t('pages.admin.agentPlan.closed', 'Ended')} value={formatTimestamp(plan.closed_at)} />
          )}
        </Box>
      </Stack>
    </Paper>
  );
}

type PlanStep = AgentPlan['steps'][number];

/** One table of the plan: the label of the section also names the table. */
function PlanTable<Row>({ label, columns, rows, rowKey, rowTestId, testId }: {
  readonly label: string;
  readonly columns: readonly GridTableColumn<Row>[];
  readonly rows: readonly Row[];
  readonly rowKey: (row: Row) => string;
  readonly rowTestId?: (row: Row) => string;
  readonly testId?: string;
}) {
  const template = columns.map((column) => column.width ?? '1fr').join(' ');
  return (
    <Stack spacing={1}>
      <Typography variant="headingSmall" component="h2">
        {label}
      </Typography>
      <Box component="section" tabIndex={0} aria-label={label} sx={{ overflowX: 'auto' }}>
        <GridTable data-testid={testId}>
          <GridTableHeader columns={columns} gridTemplateColumns={template} />
          <GridTableBody>
            {rows.map((row) => (
              <GridTableRow
                key={rowKey(row)}
                row={row}
                columns={columns}
                gridTemplateColumns={template}
                data-testid={rowTestId?.(row)}
              />
            ))}
          </GridTableBody>
        </GridTable>
      </Box>
    </Stack>
  );
}

function stepColumns(): readonly GridTableColumn<PlanStep>[] {
  return [
    { field: 'index', label: t('pages.admin.agentPlan.column.number', 'No.'), width: '3rem', render: (step) => step.index + 1 },
    {
      field: 'summary',
      label: t('pages.admin.agentPlan.column.step', 'Step'),
      width: 'minmax(10rem, 2fr)',
      render: (step) => (
        <Box sx={{ overflowWrap: 'anywhere', minWidth: 0 }}>
          <Typography variant="bodyMedium" component="p">{step.summary}</Typography>
          {step.error_code === '' ? null : (
            <Typography variant="bodySmall" component="p" sx={{ color: 'role.text' }}>
              {t('pages.admin.agentPlan.step.error', 'Error: {{code}}', { code: step.error_code })}
            </Typography>
          )}
        </Box>
      ),
    },
    {
      field: 'danger',
      label: t('pages.admin.agentPlan.column.danger', 'Danger'),
      width: 'minmax(8rem, 1fr)',
      render: (step) => (
        <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }}>
          {stepMarks(step).map((mark) => (
            <StatusChip key={mark.label} variant="chip" tone={mark.tone} label={mark.label} />
          ))}
        </Box>
      ),
    },
    {
      field: 'status',
      label: t('pages.admin.agentPlan.column.status', 'Status'),
      width: 'minmax(6rem, 1fr)',
      render: (step) => <StatusChip tone={stepStatusTone(step.status)} label={stepStatusLabel(step.status)} />,
    },
  ];
}

export function AgentPlanSteps({ plan }: { readonly plan: AgentPlan }) {
  return (
    <PlanTable
      label={t('pages.admin.agentPlan.steps', 'Steps')}
      columns={stepColumns()}
      rows={plan.steps}
      rowKey={(step) => String(step.index)}
      rowTestId={(step) => `agent-plan-step-${String(step.index)}`}
    />
  );
}

/** A value of the comparison: text as it is, anything else as JSON; an absent one is a dash. */
function valueText(value: unknown): string {
  if (value === undefined || value === null || value === '') return '—';
  return typeof value === 'string' ? value : JSON.stringify(value);
}

function beforeText(change: AgentPlanChange): string {
  return change.redacted === undefined || change.redacted === '' ? valueText(change.before) : '—';
}

/** A hidden value shows its fingerprint, never itself. */
function afterText(change: AgentPlanChange): string {
  if (change.redacted === undefined || change.redacted === '') return valueText(change.after);
  return change.fingerprint === undefined || change.fingerprint === ''
    ? t('pages.admin.agentPlan.hidden', 'Hidden')
    : t('pages.admin.agentPlan.hiddenFingerprint', 'Hidden (fingerprint {{fingerprint}})', { fingerprint: change.fingerprint });
}

/** The whole value, wrapped: the reader decides on it, so it is never cut to one line. */
function ValueCell({ children }: { readonly children: string }) {
  return (
    <Typography variant="bodyMedium" component="p" sx={{ overflowWrap: 'anywhere', whiteSpace: 'pre-wrap', minWidth: 0 }}>
      {children}
    </Typography>
  );
}

/** Wide enough for the word "Step" in the header; the rows share the same template. */
export const STEP_NUMBER_WIDTH = '4.5rem';

export function changeColumns(): readonly GridTableColumn<AgentPlanChange>[] {
  return [
    { field: 'step', label: t('pages.admin.agentPlan.column.step', 'Step'), width: STEP_NUMBER_WIDTH, render: (change) => change.step + 1 },
    { field: 'field', label: t('pages.admin.agentPlan.column.field', 'Field'), width: 'minmax(8rem, 1fr)', render: (change) => <ValueCell>{change.field}</ValueCell> },
    { field: 'before', label: t('pages.admin.agentPlan.column.now', 'Now'), width: 'minmax(6rem, 1fr)', render: (change) => <ValueCell>{beforeText(change)}</ValueCell> },
    { field: 'after', label: t('pages.admin.agentPlan.column.after', 'After'), width: 'minmax(6rem, 1fr)', render: (change) => <ValueCell>{afterText(change)}</ValueCell> },
  ];
}

export function AgentPlanChanges({ plan }: { readonly plan: AgentPlan }) {
  if (plan.diff.length === 0) return null;
  return (
    <PlanTable
      label={t('pages.admin.agentPlan.changes', 'What changes')}
      columns={changeColumns()}
      rows={plan.diff}
      rowKey={(change) => `${String(change.step)}:${change.field}`}
      testId="agent-plan-changes"
    />
  );
}
