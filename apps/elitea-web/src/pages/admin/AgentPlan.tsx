/**
 * Console › one plan an agent made (ADR-0064 section 5, issue 3821), at
 * `/plans/$planId`: the link an agent gives its person.
 *
 * Opening the page reads the plan and does nothing else. The person reads what
 * the server says the plan changes, then:
 *  - confirms a plan that grants access, adds an outside endpoint or is
 *    dangerous; the agent applies it with its next call;
 *  - applies a critical plan here, as a console action of their own, with a
 *    recent sign-in (`useCriticalActionSignIn` in the layout does the round trip);
 *  - or approves a critical plan for the client that made it, after a new
 *    sign-in (`AgentPlanApproval`, issue 3836);
 *  - or discards it.
 *
 * The server decides which (`decision`), whose plan it is (404 for another
 * person) and whether the typed name is right.
 */
import { useState, type ReactNode } from 'react';

import { useParams } from '@tanstack/react-router';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';

import type { AgentPlan } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { PageHeader } from '@/shared/ui/page-frame';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AdminDangerousActionDialog } from './AdminDangerousActionDialog';
import { AgentPlanApproval } from './AgentPlanApproval';
import { AgentPlanSlots } from './AgentPlanSlots';
import { AgentPlanChanges, AgentPlanSteps, AgentPlanSummary } from './AgentPlanDetails';
import {
  agentPlanFailure,
  useAgentPlan,
  useApplyAgentPlan,
  useConfirmAgentPlan,
  useDiscardAgentPlan,
} from './api/adminAgentPlanApi';

function reachOf(plan: AgentPlan): { readonly count: number | undefined; readonly unit: 'projects' | 'people' } {
  if (plan.people !== null) return { count: plan.people, unit: 'people' };
  return { count: plan.projects ?? undefined, unit: 'projects' };
}

interface DecisionProps {
  readonly plan: AgentPlan;
  readonly open: boolean;
  readonly onClose: () => void;
}

function ConfirmDialog({ plan, open, onClose }: DecisionProps) {
  const confirm = useConfirmAgentPlan(plan.id);
  return (
    <AdminDangerousActionDialog
      open={open}
      action="POST /api/v2/console/plans/{planID}/confirm"
      title={t('pages.admin.agentPlan.confirm.title', 'Confirm the plan')}
      change={plan.summary}
      reach={reachOf(plan)}
      target={plan.target}
      confirmLabel={t('pages.admin.agentPlan.confirm.button', 'Confirm')}
      pending={confirm.isPending}
      error={confirm.isError ? agentPlanFailure(confirm.error) : null}
      onClose={() => {
        confirm.reset();
        onClose();
      }}
      onConfirm={(reason, typedName) => confirm.mutate({ digest: plan.digest, typedName, reason }, { onSuccess: onClose })}
    />
  );
}

function ApplyDialog({ plan, open, onClose }: DecisionProps) {
  const apply = useApplyAgentPlan(plan.id);
  return (
    <AdminDangerousActionDialog
      open={open}
      action="POST /api/v2/console/plans/{planID}/apply"
      title={t('pages.admin.agentPlan.apply.title', 'Apply the plan')}
      change={plan.summary}
      reach={reachOf(plan)}
      target={plan.target}
      confirmLabel={t('pages.admin.agentPlan.apply.button', 'Apply')}
      pending={apply.isPending}
      error={apply.isError ? agentPlanFailure(apply.error) : null}
      onClose={() => {
        apply.reset();
        onClose();
      }}
      onConfirm={(reason, typedName) => apply.mutate({ digest: plan.digest, typedName, reason }, { onSuccess: onClose })}
    />
  );
}

function PlanActions({ plan }: { readonly plan: AgentPlan }) {
  const [deciding, setDeciding] = useState(false);
  const discard = useDiscardAgentPlan(plan.id);
  if (plan.state !== 'ready' && plan.state !== 'pending_slots') return null;
  const close = () => setDeciding(false);
  return (
    <Stack spacing={1}>
      {discard.isError ? (
        <Alert severity="error" data-testid="agent-plan-discard-error">
          {agentPlanFailure(discard.error)}
        </Alert>
      ) : null}
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }}>
        {plan.decision !== 'confirm' && plan.decision !== 'apply' ? null : (
          <Button variant="elitea" color="primary" onClick={() => setDeciding(true)} data-testid="agent-plan-decide">
            {plan.decision === 'apply'
              ? t('pages.admin.agentPlan.apply.open', 'Apply the plan')
              : t('pages.admin.agentPlan.confirm.open', 'Confirm the plan')}
          </Button>
        )}
        <Button
          variant="elitea"
          color="tertiary"
          disabled={discard.isPending}
          onClick={() => discard.mutate()}
          data-testid="agent-plan-discard"
        >
          {t('pages.admin.agentPlan.discard', 'Discard the plan')}
        </Button>
      </Box>
      <ConfirmDialog plan={plan} open={deciding && plan.decision === 'confirm'} onClose={close} />
      <ApplyDialog plan={plan} open={deciding && plan.decision === 'apply'} onClose={close} />
    </Stack>
  );
}

function PlanBody({ planId }: { readonly planId: string }): ReactNode {
  const plan = useAgentPlan(planId);
  if (plan.data !== undefined) {
    return (
      <Stack spacing={3}>
        <AgentPlanSummary plan={plan.data} />
        <AgentPlanSlots plan={plan.data} />
        <AgentPlanSteps plan={plan.data} />
        <AgentPlanChanges plan={plan.data} />
        <AgentPlanApproval plan={plan.data} search={window.location.search} />
        <PlanActions plan={plan.data} />
      </Stack>
    );
  }
  if (plan.isPending) return <LinearProgress />;
  return (
    <Alert severity="error" data-testid="agent-plan-load-error">
      {agentPlanFailure(plan.error)}
    </Alert>
  );
}

export function AdminAgentPlan(): ReactNode {
  // The route's one parameter (`router.tsx`).
  const { planId } = useParams({ strict: false }) as { readonly planId?: string };
  return (
    <DrawerPage sx={{ padding: { xs: 2, sm: 3 }, gap: 2 }} data-testid="agent-plan">
      <PageHeader title={t('pages.admin.agentPlan.title', 'Plan of an agent')} />
      {planId === undefined ? null : <PlanBody key={planId} planId={planId} />}
    </DrawerPage>
  );
}
