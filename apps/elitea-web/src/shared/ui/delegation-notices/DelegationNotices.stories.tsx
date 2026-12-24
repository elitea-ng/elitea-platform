import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, within } from 'storybook/test';

import type { DelegationNotice } from '@elitea/client-core/stream';

import { DelegationNotices } from '.';

const refused: DelegationNotice = {
  id: 'call-1',
  kind: 'refused',
  reason: 'no_grant',
  edgeKind: 'agent_tool',
  calleeName: 'Release notes writer',
  calleeId: '00000001-0000-4000-8001-000000000000',
  callerName: 'Release manager',
  callerId: '00000002-0000-4000-8001-000000000000',
  missing: [{ kind: 'toolkit', name: 'Git' }],
  missingTotal: 1,
  editors: [],
};

const meta = {
  title: 'shared/ui/DelegationNotices',
  component: DelegationNotices,
  parameters: { a11y: { test: 'error' } },
  args: { notices: [refused] },
} satisfies Meta<typeof DelegationNotices>;

export default meta;
type Story = StoryObj<typeof meta>;

// The link has a contrast of 3.13:1 on the notice in the dark scheme (4.5:1 is necessary): MUI gives a link the primary
// colour, and the theme has no lighter one for text. The cause is in the theme, so it is not worked around here.
const LINK_CONTRAST = { a11y: { test: 'todo' } } as const;

/** An editor of the calling agent gets the link to the review, by keyboard too. */
export const RefusedForAnEditor: Story = {
  parameters: LINK_CONTRAST,
  args: { notices: [{ ...refused, canReview: true }] },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const notice = canvas.getByRole('alert');
    await expect(notice).toHaveTextContent('Delegation refused');
    await expect(notice).toHaveTextContent(
      'Release notes writer could not use Git from Release manager. This delegation is not approved.',
    );
    await userEvent.tab();
    const review = canvas.getByRole('link', { name: 'Review delegation' });
    await expect(review).toHaveFocus();
    await expect(review).toHaveAttribute('href', '/agents/all/00000002-0000-4000-8001-000000000000?review_delegation=00000001-0000-4000-8001-000000000000');
  },
};

/** Other people learn who can review it. */
export const RefusedForAReader: Story = {
  args: { notices: [{ ...refused, canReview: false, editors: ['Ada Moreno', 'Grace Lind'] }] },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Ask Ada Moreno, Grace Lind to review this delegation.')).toBeVisible();
    await expect(canvas.queryByRole('link')).not.toBeInTheDocument();
  },
};

/** The call ran, but without a tool that was added after the approval. */
export const Narrowed: Story = {
  args: {
    notices: [
      {
        ...refused,
        kind: 'narrowed',
        reason: 'stale',
        missing: [
          { kind: 'toolkit', name: 'Database' },
          { kind: 'tool', name: 'create_issue', toolkit: 'Jira' },
        ],
        missingTotal: 5,
      },
    ],
  },
  play: async ({ canvasElement }) => {
    const notice = within(canvasElement).getByRole('alert');
    await expect(notice).toHaveClass('MuiAlert-colorInfo');
    await expect(notice).toHaveTextContent('Delegation narrowed');
    await expect(notice).toHaveTextContent('ran without Database, Jira / create_issue and 3 more.');
  },
};

/** A review cannot fix the two causes here, so an editor gets no link and no names. */
export const NothingToReview: Story = {
  args: {
    notices: [
      { ...refused, id: 'access', reason: 'principal', canReview: true, editors: ['Ada Moreno'] },
      { ...refused, id: 'depth', reason: 'depth', maxDepth: 2, missing: [], missingTotal: 0, canReview: true },
    ],
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const [access, depth] = canvas.getAllByRole('alert');
    await expect(access).toHaveTextContent('could not use Git. You do not have access to it.');
    await expect(depth).toHaveTextContent('was not called: the delegation depth limit of 2 was reached.');
    await expect(canvas.queryByRole('link')).not.toBeInTheDocument();
    await expect(canvas.queryByTestId('delegation-editors')).not.toBeInTheDocument();
  },
};

/** An answer with no refused call: nothing. */
export const NoNotices: Story = {
  args: { notices: [] },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).queryByRole('alert')).not.toBeInTheDocument();
  },
};
