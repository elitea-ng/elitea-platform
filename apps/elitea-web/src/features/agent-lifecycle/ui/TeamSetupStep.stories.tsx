import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import type { TeamImportSetupPlan } from '@/shared/api/generated/model';
import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';

import { useTeamSetupChoices } from '../model/useTeamSetupChoices';
import { TeamSetupStep } from './TeamSetupStep';

/*
 * The setup step of a team import (#4113) in the three approval modes: the
 * person may approve, the project asks for a request, and the person has no
 * right. The box starts empty in all three.
 */
const CAPS = { max_model_turns: 0, max_records_read: 0, max_spend: 0 };

function planOf(approval: TeamImportSetupPlan['approval']): TeamImportSetupPlan {
  return {
    approval,
    delegations: [
      {
        caller_import_uuid: 'lead',
        callee_import_uuid: 'impl',
        caller_name: 'Coordinator',
        callee_name: 'Implementer',
        toolkits: [
          {
            import_uuid: 'gh',
            name: 'GitHub',
            type: 'github',
            all_tools: false,
            tools: [
              { name: 'get_issue', access: 'read' },
              { name: 'create_pull_request', access: 'write' },
            ],
            allowed_targets: [],
            target_list_required: false,
          },
        ],
      },
    ],
    toolkits: [{ import_uuid: 'gh', name: 'GitHub', type: 'github', credential_fields: [{ field: 'github_configuration', types: ['github'] }], supports_always_draft: true, always_draft: true }],
    agents: [
      {
        import_uuid: 'impl',
        name: 'Implementer',
        risk_tier: 'medium',
        model_capability: 'reasoning',
        models: [{ name: 'thinker', project_id: '00000000-0000-0000-0000-000000000001', matches: true }],
      },
    ],
    tiers: [
      { tier: 'low', caps: { max_tool_calls: 200, ...CAPS } },
      { tier: 'medium', caps: { max_tool_calls: 120, ...CAPS } },
      { tier: 'high', caps: { max_tool_calls: 50, ...CAPS } },
      { tier: 'critical', caps: { max_tool_calls: 10, ...CAPS } },
    ],
  };
}

const NO_REUSE: ReadonlySet<string> = new Set();

function Step({ approval }: { readonly approval: TeamImportSetupPlan['approval'] }): ReactNode {
  const plan = planOf(approval);
  const choices = useTeamSetupChoices(plan, NO_REUSE);
  return (
    <Box sx={{ maxWidth: '40rem', padding: 2 }}>
      <TeamSetupStep state={{ status: 'ready', plan }} choices={choices} projectId={undefined} reused={NO_REUSE} testIdPrefix="story" />
    </Box>
  );
}

const meta = {
  title: 'features/agent-lifecycle/TeamSetupStep',
  component: Step,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof Step>;

export default meta;
type Story = StoryObj<typeof meta>;

function story(variant: keyof typeof STORY_VARIANTS, approval: TeamImportSetupPlan['approval'], box: RegExp): Story {
  return {
    args: { approval },
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      const canvas = within(canvasElement);
      await expect(canvas.getByTestId('story-setup-delegation')).toHaveTextContent('Write: create_pull_request');
      await expect(canvas.getByRole('checkbox', { name: box })).not.toBeChecked();
      await expect(canvas.getByTestId('story-setup-no-credential')).toBeInTheDocument();
      await expectVariant(canvasElement, STORY_VARIANTS[variant]);
    },
  };
}

export const MayApproveDark = story('dark', { mode: 'approve' }, /^Approve these 1 delegation grants$/);
export const MayApproveLight = story('light', { mode: 'approve' }, /^Approve these 1 delegation grants$/);
export const MayApproveRightToLeft = story('rtl', { mode: 'approve' }, /^Approve these 1 delegation grants$/);
export const RequestApproval = story('light', { mode: 'request' }, /^Request approval of these 1 delegation grants$/);
export const NoApprovalRight = story('light', { mode: 'none', reason: 'no_right' }, /^Approve these 1 delegation grants$/);
