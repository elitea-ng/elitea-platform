import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { GrantToolList, LegacyTriggerList, WebhookTable } from '@/entities/inbound-webhook';
import type { InboundWebhook, InboundWebhookGrantCandidates, LegacyInboundTrigger } from '@/shared/api/generated/model';
import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';
import { StoryShell } from '@/test/StoryShell';

/*
 * The parts of the Inbound webhooks page that are props only (ADR-0069, story
 * 4589): the table of the project, the tools of the grant dialog with the
 * reason a tool cannot be named, and the old triggers that end at the switch.
 * The data is props: no mocked server. Each state is shown in the five
 * variants the page templates are shown in (ADR-0062 stage 3).
 */
const noop = (): void => undefined;

const ME = '00000041-0000-4000-8001-000000000000';
const OTHER = '00000042-0000-4000-8001-000000000000';

function webhook(id: string, over: Partial<InboundWebhook>): InboundWebhook {
  return {
    id,
    name: 'Alerts',
    application_id: '00000007-0000-4000-8001-000000000000',
    version_id: '00000012-0000-4000-8001-000000000000',
    application_name: 'Support agent',
    version_name: 'v3',
    target_kind: 'agent',
    state: 'active',
    owner_id: ME,
    caller_is_owner: true,
    address: `/api/v2/hooks/${id}`,
    auth_mode: 'hmac_sha256',
    provider: 'custom',
    on_approval_required: 'notify_and_wait',
    created_by: ME,
    created_at: '2026-12-23T09:00:00Z',
    last_used_at: '2026-12-24T10:30:00Z',
    ...over,
  };
}

const WEBHOOKS: readonly InboundWebhook[] = [
  webhook('00000001-0000-4000-8001-000000000000', {
    grant: { id: '00000091-0000-4000-8001-000000000000', state: 'active', expires_at: '2027-01-08T09:00:00Z', tool_count: 2 },
  }),
  webhook('00000002-0000-4000-8001-000000000000', {
    name: 'Deploy events',
    target_kind: 'pipeline',
    application_name: 'Release pipeline',
    version_name: 'v7',
    owner_id: OTHER,
    caller_is_owner: false,
    provider: 'github',
  }),
  webhook('00000003-0000-4000-8001-000000000000', {
    name: 'Billing alerts',
    state: 'paused',
    grant: { id: '00000092-0000-4000-8001-000000000000', state: 'lapsed', lapse_reason: 'version_moved', expires_at: '2027-01-01T09:00:00Z', tool_count: 1 },
  }),
];

const OWNERS = new Map([
  [ME, 'Mia Owner'],
  [OTHER, 'Omar Other'],
]);

const CANDIDATES: InboundWebhookGrantCandidates = {
  can_grant: true,
  caller_is_owner: true,
  tier: 'high',
  governed: false,
  max_tools: 16,
  not_listed: [],
  limits: { default_days: 14, max_days: 30, max_runs_per_hour: 60, max_uses_per_day: 500, max_spend_per_day: 0 },
  tools: [
    { toolkit_name: 'github', tool_name: 'create_issue', category: 'write', stops_because: ['policy'], can_be_named: true, has_target_list: true, targets: ['acme/support'], any_target: false },
    { toolkit_name: 'slack', tool_name: 'post_message', category: 'external_send', stops_because: ['policy'], can_be_named: true, has_target_list: false, targets: [], any_target: true },
    { toolkit_name: 'github', tool_name: 'merge_pull', category: 'write', stops_because: ['policy'], can_be_named: false, reason: 'tier_requires_hitl', has_target_list: true, targets: ['acme/support'], any_target: false },
    { toolkit_name: 'github', tool_name: 'push_file', category: 'write', stops_because: ['untrusted_input'], can_be_named: false, reason: 'conditional_candidate', has_target_list: true, targets: ['acme/support'], any_target: false },
    { toolkit_name: 'jira', tool_name: 'comment', category: 'write', stops_because: ['policy'], can_be_named: false, reason: 'target_list_required', has_target_list: false, targets: [], any_target: false },
  ],
};

const OLD_TRIGGERS: readonly LegacyInboundTrigger[] = [
  {
    application_id: '00000007-0000-4000-8001-000000000000',
    version_id: '00000013-0000-4000-8001-000000000000',
    application_name: 'Release pipeline',
    version_name: 'v1',
    target_kind: 'pipeline',
    provider: 'github',
    auth_mode: 'hmac_sha256',
    created_by: ME,
    created_at: '2026-01-02T09:00:00Z',
    last_used_at: '2026-12-20T10:00:00Z',
  },
];

function Frame({ children }: { readonly children: ReactNode }): ReactNode {
  return <Box sx={{ padding: 3, display: 'flex', flexDirection: 'column', gap: 3 }}>{children}</Box>;
}

const STATES = {
  mine: { shown: 'Alerts', node: <WebhookTable webhooks={WEBHOOKS.slice(0, 1)} isReadOnly={false} busy={false} onAction={noop} /> },
  manager: {
    shown: 'Omar Other',
    node: <WebhookTable webhooks={WEBHOOKS} isReadOnly={false} busy={false} showTarget owners={OWNERS} onAction={noop} />,
  },
  empty: { shown: 'You have no webhooks on this version yet.', node: <WebhookTable webhooks={[]} isReadOnly={false} busy={false} onAction={noop} /> },
  tools: { shown: 'Cannot be named', node: <GrantToolList candidates={CANDIDATES} selected={new Set(['github/create_issue'])} onToggle={noop} /> },
  noTools: { shown: 'low tier', node: <GrantToolList candidates={{ ...CANDIDATES, tier: 'low', tools: [] }} selected={new Set()} onToggle={noop} /> },
  old: { shown: 'Ends at the switch', node: <LegacyTriggerList triggers={OLD_TRIGGERS} truncated={false} /> },
} as const satisfies Record<string, { shown: string; node: ReactNode }>;

type StateName = keyof typeof STATES;
type VariantName = keyof typeof STORY_VARIANTS;

const meta = {
  title: 'entities/inbound-webhook/InboundWebhooksPage',
  component: Frame,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof Frame>;

export default meta;
type Story = StoryObj<typeof meta>;

function story(state: StateName, variant: VariantName): Story {
  const { node, shown } = STATES[state];
  return {
    args: { children: node },
    decorators: [
      (Page) => (
        <StoryShell path="/settings/inbound-webhooks">
          <Page />
        </StoryShell>
      ),
    ],
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      await expect(await within(canvasElement).findByText(new RegExp(shown))).toBeInTheDocument();
      await expectVariant(canvasElement, STORY_VARIANTS[variant]);
    },
  };
}

export const MineDark = story('mine', 'dark');
export const MineLight = story('mine', 'light');
export const MineForeignBrand = story('mine', 'foreign');
export const MineRightToLeft = story('mine', 'rtl');
export const MineCompact = story('mine', 'compact');

export const ManagerDark = story('manager', 'dark');
export const ManagerLight = story('manager', 'light');
export const ManagerForeignBrand = story('manager', 'foreign');
export const ManagerRightToLeft = story('manager', 'rtl');
export const ManagerCompact = story('manager', 'compact');

export const EmptyDark = story('empty', 'dark');
export const EmptyLight = story('empty', 'light');
export const EmptyForeignBrand = story('empty', 'foreign');
export const EmptyRightToLeft = story('empty', 'rtl');
export const EmptyCompact = story('empty', 'compact');

export const ToolsDark = story('tools', 'dark');
export const ToolsLight = story('tools', 'light');
export const ToolsForeignBrand = story('tools', 'foreign');
export const ToolsRightToLeft = story('tools', 'rtl');
export const ToolsCompact = story('tools', 'compact');

export const NoToolsDark = story('noTools', 'dark');
export const NoToolsLight = story('noTools', 'light');
export const NoToolsForeignBrand = story('noTools', 'foreign');
export const NoToolsRightToLeft = story('noTools', 'rtl');
export const NoToolsCompact = story('noTools', 'compact');

export const OldTriggersDark = story('old', 'dark');
export const OldTriggersLight = story('old', 'light');
export const OldTriggersForeignBrand = story('old', 'foreign');
export const OldTriggersRightToLeft = story('old', 'rtl');
export const OldTriggersCompact = story('old', 'compact');
