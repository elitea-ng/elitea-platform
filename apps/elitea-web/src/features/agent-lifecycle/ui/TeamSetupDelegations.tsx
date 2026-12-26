/**
 * The delegation grants of a team import (#4113): for each agent that may call
 * another, the toolkits and tools the call reaches, read and write apart, and
 * the one box that approves them. The approval is an ADR-0044 sign-off by a
 * person, so the box starts empty, is off for a person who may not give it, and
 * nothing in the file can tick it.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';

import type { TeamImportSetupPlan } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox/BaseCheckbox';

import type { TeamSetupChoices } from '../model/useTeamSetupChoices';
import { mutedSx, TeamSetupSection } from './TeamSetupSection';

type Delegation = TeamImportSetupPlan['delegations'][number];
type DelegationToolkit = Delegation['toolkits'][number];

function toolLines(toolkit: DelegationToolkit): readonly string[] {
  if (toolkit.all_tools) return [t('features.agentLifecycle.import.setup.allTools', 'All tools of the toolkit, read and write.')];
  const named = (access: 'read' | 'write'): string[] => toolkit.tools.filter((tool) => tool.access === access).map((tool) => tool.name);
  const read = named('read');
  const write = named('write');
  return [
    ...(read.length > 0 ? [t('features.agentLifecycle.import.setup.readTools', 'Read: {{tools}}', { tools: read.join(', ') })] : []),
    ...(write.length > 0 ? [t('features.agentLifecycle.import.setup.writeTools', 'Write: {{tools}}', { tools: write.join(', ') })] : []),
  ];
}

function DelegationRow({ delegation, testIdPrefix }: { readonly delegation: Delegation; readonly testIdPrefix: string }): ReactNode {
  return (
    <Box data-testid={`${testIdPrefix}-setup-delegation`}>
      <Typography variant="labelMedium">
        {t('features.agentLifecycle.import.setup.delegation', '{{caller}} may call {{callee}}, which holds:', { caller: delegation.caller_name, callee: delegation.callee_name })}
      </Typography>
      {delegation.toolkits.map((toolkit) => (
        <Box key={toolkit.import_uuid} sx={{ paddingLeft: 2 }}>
          <Typography variant="bodySmall">{toolkit.name === toolkit.type ? toolkit.name : `${toolkit.name} (${toolkit.type})`}</Typography>
          {toolLines(toolkit).map((line) => (
            <Typography key={line} variant="bodySmall" sx={mutedSx}>
              {line}
            </Typography>
          ))}
          {toolkit.target_list_required && (
            <Typography variant="bodySmall" role="note" sx={{ color: 'role.warning' }} data-testid={`${testIdPrefix}-setup-targets-needed`}>
              {t('features.agentLifecycle.import.setup.targetsNeeded', 'This project asks for a list of allowed targets on this toolkit first. The grant is not requested until it has one.')}
            </Typography>
          )}
        </Box>
      ))}
    </Box>
  );
}

function approvalLabel(plan: TeamImportSetupPlan): string {
  const count = plan.delegations.length;
  return plan.approval.mode === 'request'
    ? t('features.agentLifecycle.import.setup.requestApproval', 'Request approval of these {{count}} delegation grants', { count })
    : t('features.agentLifecycle.import.setup.approve', 'Approve these {{count}} delegation grants', { count });
}

function approvalNote(plan: TeamImportSetupPlan): string {
  if (plan.approval.mode === 'request') {
    return t('features.agentLifecycle.import.setup.requestNote', 'This project needs a different person to decide. That person finds the request on the grant.');
  }
  if (plan.approval.mode === 'none' && plan.approval.reason === 'second_approver_required') {
    return t('features.agentLifecycle.import.setup.secondNote', 'This project needs a second person to approve. The grants stay pending after the import.');
  }
  if (plan.approval.mode === 'none') {
    return t(
      'features.agentLifecycle.import.setup.noRightNote',
      'You may not approve delegations in this project. The grants stay pending. A person who can edit the agents approves them with "Review delegation" on the Tools row of the lead.',
    );
  }
  return t('features.agentLifecycle.import.setup.approveNote', 'Your approval is recorded under your name, the same as an approval on the Tools row.');
}

export interface TeamSetupDelegationsProps {
  readonly plan: TeamImportSetupPlan;
  readonly choices: TeamSetupChoices;
  readonly testIdPrefix: string;
}

export function TeamSetupDelegations({ plan, choices, testIdPrefix }: TeamSetupDelegationsProps): ReactNode {
  if (plan.delegations.length === 0) return null;
  return (
    <TeamSetupSection
      title={t('features.agentLifecycle.import.setup.delegationsTitle', 'Delegation grants')}
      hint={t('features.agentLifecycle.import.setup.delegationsHint', 'These agents call other agents of the team. Each call reaches only what the grant lists.')}
      testId={`${testIdPrefix}-setup-delegations`}
    >
      {plan.delegations.map((delegation) => (
        <DelegationRow key={`${delegation.caller_import_uuid}-${delegation.callee_import_uuid}`} delegation={delegation} testIdPrefix={testIdPrefix} />
      ))}
      <FormControlLabel
        disabled={plan.approval.mode === 'none'}
        control={<BaseCheckbox size="small" checked={choices.approve} onChange={(event) => choices.setApprove(event.target.checked)} />}
        label={approvalLabel(plan)}
        data-testid={`${testIdPrefix}-setup-approve`}
      />
      <Typography variant="bodySmall" sx={mutedSx}>
        {approvalNote(plan)}
      </Typography>
    </TeamSetupSection>
  );
}
