import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { expect, userEvent, within } from 'storybook/test';

import type { NormalizedNotification } from '../api/normalize';
import { groupNotifications } from '../lib/group';
import { NotificationRow } from './NotificationRow';

/*
 * One row of the bell and of the Notifications page. The link and the mark
 * button are in the row all the time: nothing appears or goes on hover.
 */
const PROJECT = '00000007-0000-4000-8001-000000000000';
const NOW = Date.now();

function row(id: number, eventType: string, meta: Record<string, string>, isSeen = false, minutesAgo = 27): NormalizedNotification {
  return {
    id: `0000000${id}-0000-4000-8001-000000000000`,
    eventType,
    createdAt: new Date(NOW - minutesAgo * 60_000).toISOString(),
    isSeen,
    meta,
  } as unknown as NormalizedNotification;
}

const CONVERSATION = '00000008-0000-4000-8001-000000000000';
/** A project signal as the server writes it: with the relative link that names its scope, which is what gives the row its "Open the signal" action. */
const SIGNAL = {
  kind: 'signal',
  signal_type: 'platform.chain_broken',
  severity: 'critical',
  category: 'platform',
  scope: 'project',
  subject: 'platform',
  linkScope: 'project',
  link: `/security/signals/00000009-0000-4000-8001-000000000000?scope=project&project=${PROJECT}`,
  projectId: PROJECT,
};
/** A finished run opens its conversation, so the row needs the conversation and its project. */
const RUN = { message: 'The run finished.', conversationUuid: CONVERSATION, projectId: PROJECT };

function Frame({ rows, context }: { readonly rows: readonly NormalizedNotification[]; readonly context: 'panel' | 'page' }) {
  const [group] = groupNotifications([...rows]);
  if (group === undefined) return null;
  const root = createRootRoute();
  const index = createRoute({
    getParentRoute: () => root,
    path: '/',
    component: () => (
      <Box component="ul" sx={{ m: 0, p: 0, width: '26rem', maxWidth: '100%' }}>
        <NotificationRow group={group} projectId={PROJECT} context={context} />
      </Box>
    ),
  });
  const router = createRouter({ routeTree: root.addChildren([index]), history: createMemoryHistory({ initialEntries: ['/'] }) });
  return (
    <QueryClientProvider client={new QueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  );
}

const meta = { title: 'Features/Notifications/NotificationRow', component: Frame } satisfies Meta<typeof Frame>;
export default meta;
type Story = StoryObj<typeof meta>;

/** A critical security signal that came four times: one row with a count. */
export const GroupedSignal: Story = {
  args: { context: 'panel', rows: [0, 1, 2, 3].map((n) => row(n + 1, 'security_signal', SIGNAL, false, 27 + n)) },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(await canvas.findByTestId('notification-action')).toBeVisible();
    await expect(canvas.getByTestId('notification-mark-toggle')).toBeVisible();
    await expect(canvas.getByText(/4 times/)).toBeVisible();
  },
};

/** An unread notice of a finished run. */
export const UnreadRun: Story = {
  args: { context: 'panel', rows: [row(5, 'run_finished', { message: 'The run finished.' })] },
};

/** A read row is plain: no dot, no bold title. */
export const ReadRow: Story = {
  args: { context: 'panel', rows: [row(6, 'personal_access_token_expiring', { tokenName: 'ci-token' }, true, 600)] },
};

/** A type the app does not know shows the server's sentence and no raw type name. */
export const UnknownType: Story = {
  args: { context: 'page', rows: [row(7, 'something_new', { message: 'A thing happened that has no mapping yet.' })] },
};

/** Hovering the row changes nothing: the link and the mark button stay where they were, no control appears. */
export const HoverChangesNothing: Story = {
  args: { context: 'panel', rows: [row(8, 'run_finished', RUN)] },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const action = await canvas.findByTestId('notification-action');
    const before = canvas.getAllByRole('button').length;
    await userEvent.hover(action);
    await expect(action).toBeVisible();
    await expect(canvas.getAllByRole('button')).toHaveLength(before);
  },
};
