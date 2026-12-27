/**
 * The agents of a team import (#4113): the risk tier of each, with the tool-call
 * cap the platform sets at that tier, and its model. The tier and the model the
 * file suggests are prefilled and can be changed here.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { TeamImportSetupPlan } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { SingleSelect, type SingleSelectOption } from '@/shared/ui/SingleSelect';

import type { TeamSetupChoices } from '../model/useTeamSetupChoices';
import { mutedSx, TeamSetupSection } from './TeamSetupSection';

type PlanAgent = TeamImportSetupPlan['agents'][number];

const TIER_LABELS: Readonly<Record<string, () => string>> = {
  low: () => t('features.agentLifecycle.import.setup.tierLow', 'Low'),
  medium: () => t('features.agentLifecycle.import.setup.tierMedium', 'Medium'),
  high: () => t('features.agentLifecycle.import.setup.tierHigh', 'High'),
  critical: () => t('features.agentLifecycle.import.setup.tierCritical', 'Critical'),
};

function tierOptions(plan: TeamImportSetupPlan): SingleSelectOption[] {
  return plan.tiers.map((entry) => ({ value: entry.tier, label: TIER_LABELS[entry.tier]?.() ?? entry.tier }));
}

/** The words for the cap of a tier: the number, or that there is none. */
function capText(plan: TeamImportSetupPlan, tier: string): string {
  const cap = plan.tiers.find((entry) => entry.tier === tier)?.caps.max_tool_calls ?? 0;
  return cap === 0
    ? t('features.agentLifecycle.import.setup.noCap', 'No tool-call cap at this tier.')
    : t('features.agentLifecycle.import.setup.cap', 'At most {{count}} tool calls in a run at this tier.', { count: cap });
}

/** A line when the agent's own run caps ask for more than the tier allows: the server refuses that import. */
function overCapText(plan: TeamImportSetupPlan, agent: PlanAgent, tier: string): string | undefined {
  const cap = plan.tiers.find((entry) => entry.tier === tier)?.caps.max_tool_calls ?? 0;
  const asked = agent.run_caps_tool_calls ?? 0;
  if (cap === 0 || asked <= cap) return undefined;
  return t('features.agentLifecycle.import.setup.overCap', 'This agent asks for {{asked}} tool calls. This tier allows {{cap}}. Choose a lower tier or change the agent.', { asked, cap });
}

function modelOptions(agent: PlanAgent): SingleSelectOption[] {
  return agent.models.map((model) => ({
    value: `${model.project_id}/${model.name}`,
    label: model.display_name ?? model.name,
    ...(model.matches ? { description: t('features.agentLifecycle.import.setup.modelMatches', 'Suits what the file suggests') } : {}),
  }));
}

function AgentRow({ agent, plan, choices, testIdPrefix }: { readonly agent: PlanAgent; readonly plan: TeamImportSetupPlan; readonly choices: TeamSetupChoices; readonly testIdPrefix: string }): ReactNode {
  const tier = choices.tierOf(agent.import_uuid);
  const model = choices.modelOf(agent.import_uuid);
  const over = overCapText(plan, agent, tier);
  return (
    <Box data-testid={`${testIdPrefix}-setup-agent`} sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <Typography variant="labelMedium">{agent.name}</Typography>
      <SingleSelect
        label={t('features.agentLifecycle.import.setup.tier', 'Risk tier')}
        value={tier}
        options={tierOptions(plan)}
        onChange={(value) => choices.setTier(agent.import_uuid, value as ReturnType<TeamSetupChoices['tierOf']>)}
      />
      <Typography variant="bodySmall" sx={mutedSx} data-testid={`${testIdPrefix}-setup-cap`}>
        {capText(plan, tier)}
      </Typography>
      {over !== undefined && (
        <Typography variant="bodySmall" role="alert" sx={{ color: 'role.danger' }}>
          {over}
        </Typography>
      )}
      {agent.models.length > 0 && (
        <SingleSelect
          label={t('features.agentLifecycle.import.setup.model', 'Model')}
          placeholder={t('features.agentLifecycle.import.setup.defaultModel', 'The project default')}
          value={model === undefined ? '' : `${model.project_id}/${model.name}`}
          options={modelOptions(agent)}
          onChange={(value) => {
            const picked = agent.models.find((candidate) => `${candidate.project_id}/${candidate.name}` === value);
            if (picked !== undefined) choices.setModel(agent.import_uuid, picked.name, picked.project_id);
          }}
        />
      )}
    </Box>
  );
}

export interface TeamSetupAgentsProps {
  readonly plan: TeamImportSetupPlan;
  readonly choices: TeamSetupChoices;
  readonly testIdPrefix: string;
}

export function TeamSetupAgents({ plan, choices, testIdPrefix }: TeamSetupAgentsProps): ReactNode {
  if (plan.agents.length === 0 || plan.tiers.length === 0) return null;
  return (
    <TeamSetupSection
      title={t('features.agentLifecycle.import.setup.agentsTitle', 'Risk tier and model')}
      hint={t('features.agentLifecycle.import.setup.agentsHint', 'The tier sets how many tool calls an agent may make in a run. A new agent starts at Low.')}
      testId={`${testIdPrefix}-setup-agents`}
    >
      {plan.agents.map((agent) => (
        <AgentRow key={agent.import_uuid} agent={agent} plan={plan} choices={choices} testIdPrefix={testIdPrefix} />
      ))}
    </TeamSetupSection>
  );
}
