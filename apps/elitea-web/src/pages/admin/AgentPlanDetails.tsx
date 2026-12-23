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
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import type { AgentPlan, AgentPlanChange } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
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

export function AgentPlanSteps({ plan }: { readonly plan: AgentPlan }) {
  return (
    <Stack spacing={1} component="section">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.agentPlan.steps', 'Steps')}
      </Typography>
      <TableContainer>
        <Table size="small" aria-label={t('pages.admin.agentPlan.steps', 'Steps')}>
          <TableHead>
            <TableRow>
              <TableCell>{t('pages.admin.agentPlan.column.number', 'No.')}</TableCell>
              <TableCell>{t('pages.admin.agentPlan.column.step', 'Step')}</TableCell>
              <TableCell>{t('pages.admin.agentPlan.column.danger', 'Danger')}</TableCell>
              <TableCell>{t('pages.admin.agentPlan.column.status', 'Status')}</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {plan.steps.map((step) => (
              <TableRow key={step.index} data-testid={`agent-plan-step-${String(step.index)}`}>
                <TableCell>{step.index + 1}</TableCell>
                <TableCell sx={{ overflowWrap: 'anywhere' }}>
                  <Typography variant="bodyMedium" component="p">{step.summary}</Typography>
                  {step.error_code === '' ? null : (
                    <Typography variant="bodySmall" component="p" color="role.text">
                      {t('pages.admin.agentPlan.step.error', 'Error: {{code}}', { code: step.error_code })}
                    </Typography>
                  )}
                </TableCell>
                <TableCell>
                  <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }}>
                    {stepMarks(step).map((mark) => (
                      <StatusChip key={mark.label} variant="chip" tone={mark.tone} label={mark.label} />
                    ))}
                  </Box>
                </TableCell>
                <TableCell>
                  <StatusChip tone={stepStatusTone(step.status)} label={stepStatusLabel(step.status)} />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </TableContainer>
    </Stack>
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

export function AgentPlanChanges({ plan }: { readonly plan: AgentPlan }) {
  if (plan.diff.length === 0) return null;
  return (
    <Stack spacing={1} component="section">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.agentPlan.changes', 'What changes')}
      </Typography>
      <TableContainer>
        <Table size="small" aria-label={t('pages.admin.agentPlan.changes', 'What changes')} data-testid="agent-plan-changes">
          <TableHead>
            <TableRow>
              <TableCell>{t('pages.admin.agentPlan.column.step', 'Step')}</TableCell>
              <TableCell>{t('pages.admin.agentPlan.column.field', 'Field')}</TableCell>
              <TableCell>{t('pages.admin.agentPlan.column.now', 'Now')}</TableCell>
              <TableCell>{t('pages.admin.agentPlan.column.after', 'After')}</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {plan.diff.map((change) => (
              <TableRow key={`${String(change.step)}:${change.field}`}>
                <TableCell>{change.step + 1}</TableCell>
                <TableCell sx={{ overflowWrap: 'anywhere', minWidth: '8rem' }}>{change.field}</TableCell>
                <TableCell sx={{ overflowWrap: 'anywhere', whiteSpace: 'pre-wrap', minWidth: '6rem' }}>{beforeText(change)}</TableCell>
                <TableCell sx={{ overflowWrap: 'anywhere', whiteSpace: 'pre-wrap', minWidth: '6rem' }}>{afterText(change)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </TableContainer>
    </Stack>
  );
}
