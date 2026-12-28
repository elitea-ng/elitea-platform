/**
 * The approval of a critical plan that a client made (ADR-0064 section 5,
 * "The approval page of a critical plan"; issue 3836).
 *
 * A critical plan is applied by the person in the console. Where the deployment
 * allows it, the person may instead approve it for the client that made it: they
 * sign in again, here, and the client applies the plan once, within five minutes.
 *
 * Opening the page approves nothing. Two actions of the person do: the request
 * (name of the target and a reason, then the sign-in of Main) and, when the
 * browser comes back from the sign-in, the approval itself. Every word about the
 * client is text: its name is the one the person granted, and the plan's own
 * text is shown by `AgentPlanDetails`.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Paper from '@mui/material/Paper';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { AgentPlan, AgentPlanApproval as Approval } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

import { AdminDangerousActionDialog } from './AdminDangerousActionDialog';
import {
  agentPlanFailure,
  useCompleteAgentPlanApproval,
  useStartAgentPlanApproval,
} from './api/adminAgentPlanApi';
import { formatTimestamp } from './auditFormat';

/** The query parameter the sign-in of Main adds to the address it returns to. */
export const FRESH_FLOW_PARAM = 'fresh_flow';

/** Where the browser goes to sign in again; a test replaces it, as jsdom cannot navigate. */
export const signInNavigation = {
  go(url: string): void {
    window.location.assign(url);
  },
};

/** The flow the browser came back with, if any. It approves nothing by itself. */
export function returnedFlow(search: string): string {
  return new URLSearchParams(search).get(FRESH_FLOW_PARAM) ?? '';
}

function reachOf(plan: AgentPlan): { readonly count: number | undefined; readonly unit: 'projects' | 'people' } {
  if (plan.people !== null) return { count: plan.people, unit: 'people' };
  return { count: plan.projects ?? undefined, unit: 'projects' };
}

function Fact({ label, value, testId }: { readonly label: string; readonly value: string; readonly testId: string }) {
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

function StartDialog({ plan, open, onClose }: { readonly plan: AgentPlan; readonly open: boolean; readonly onClose: () => void }) {
  const start = useStartAgentPlanApproval(plan.id);
  return (
    <AdminDangerousActionDialog
      open={open}
      action="POST /api/v2/console/plans/{planID}/approval"
      title={t('pages.admin.agentPlan.approval.dialogTitle', 'Approve the plan for its client')}
      change={plan.summary}
      reach={reachOf(plan)}
      target={plan.target}
      confirmLabel={t('pages.admin.agentPlan.approval.start', 'Sign in again and approve')}
      pending={start.isPending}
      error={start.isError ? agentPlanFailure(start.error) : null}
      onClose={() => {
        start.reset();
        onClose();
      }}
      onConfirm={(reason, typedName) =>
        start.mutate(
          { digest: plan.digest, typedName, reason },
          // The sign-in is a route of Main on its own origin; the browser returns to this page.
          { onSuccess: (answer) => signInNavigation.go(answer.url) },
        )
      }
    />
  );
}

function ApprovalState({ approval, flow }: { readonly approval: Approval; readonly flow: string }) {
  if (approval.status === 'approved') {
    return (
      <Alert severity="success" data-testid="agent-plan-approval-approved">
        {t('pages.admin.agentPlan.approval.approved', 'Approved. The client can apply this plan once, until')}{' '}
        {approval.expires_at === null ? '' : formatTimestamp(approval.expires_at)}
      </Alert>
    );
  }
  if (approval.status === 'requested' && flow !== '' && flow === approval.flow) {
    return (
      <Alert severity="info" data-testid="agent-plan-approval-signed-in">
        {t('pages.admin.agentPlan.approval.signedIn', 'You signed in again. Approve to let the client apply this plan.')}
      </Alert>
    );
  }
  return (
    <Alert severity="info" data-testid="agent-plan-approval-none">
      {t(
        'pages.admin.agentPlan.approval.none',
        'Not approved. Signing in again and approving lets the client apply this plan once, within five minutes.',
      )}
    </Alert>
  );
}

function ApprovalActions({ plan, approval, flow }: { readonly plan: AgentPlan; readonly approval: Approval; readonly flow: string }) {
  const [asking, setAsking] = useState(false);
  const complete = useCompleteAgentPlanApproval(plan.id);
  const returned = approval.status === 'requested' && flow !== '' && flow === approval.flow;
  return (
    <Stack spacing={1}>
      {complete.isError ? (
        <Alert severity="error" data-testid="agent-plan-approval-error">
          {agentPlanFailure(complete.error)}
        </Alert>
      ) : null}
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }}>
        {returned ? (
          <Button
            variant="elitea"
            color="primary"
            disabled={complete.isPending}
            onClick={() => complete.mutate(flow)}
            data-testid="agent-plan-approval-complete"
          >
            {t('pages.admin.agentPlan.approval.complete', 'Approve the plan')}
          </Button>
        ) : null}
        {approval.status === 'approved' ? null : (
          <Button
            variant="elitea"
            color={returned ? 'tertiary' : 'primary'}
            onClick={() => setAsking(true)}
            data-testid="agent-plan-approval-open"
          >
            {t('pages.admin.agentPlan.approval.open', 'Approve for the client')}
          </Button>
        )}
      </Box>
      <StartDialog plan={plan} open={asking} onClose={() => setAsking(false)} />
    </Stack>
  );
}

/** Nothing when the console is the only way to apply the plan. */
export function AgentPlanApproval({ plan, search }: { readonly plan: AgentPlan; readonly search: string }): ReactNode {
  const approval = plan.approval;
  if (plan.state !== 'ready' || approval === null || approval === undefined || !approval.available) return null;
  const flow = returnedFlow(search);
  return (
    <Paper variant="outlined" sx={{ padding: 2 }} data-testid="agent-plan-approval">
      <Stack spacing={2}>
        <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }}>
          <Typography variant="headingSmall" component="h2">
            {t('pages.admin.agentPlan.approval.title', 'Approval for the client')}
          </Typography>
          <StatusChip
            variant="chip"
            tone={approval.status === 'approved' ? 'success' : 'warning'}
            label={approval.status === 'approved' ? t('pages.admin.agentPlan.approval.chipApproved', 'Approved') : t('pages.admin.agentPlan.approval.chipNone', 'Not approved')}
            data-testid="agent-plan-approval-state"
          />
        </Box>
        <Box sx={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(12rem, 1fr))', gap: 1.5 }}>
          <Fact
            label={t('pages.admin.agentPlan.approval.client', 'Client')}
            value={approval.client_name === '' ? plan.client : approval.client_name}
            testId="agent-plan-approval-client"
          />
          {approval.granted_at === null || approval.granted_at === undefined ? null : (
            <Fact
              label={t('pages.admin.agentPlan.approval.granted', 'Granted')}
              value={formatTimestamp(approval.granted_at)}
              testId="agent-plan-approval-granted"
            />
          )}
        </Box>
        <ApprovalState approval={approval} flow={flow} />
        <ApprovalActions plan={plan} approval={approval} flow={flow} />
      </Stack>
    </Paper>
  );
}
