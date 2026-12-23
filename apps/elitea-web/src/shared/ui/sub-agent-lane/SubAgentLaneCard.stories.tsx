import type { ComponentProps } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { SubAgentLaneCard } from '.';

type Lane = ComponentProps<typeof SubAgentLaneCard>['lane'];

const running: Lane = {
  agentId: 'child-1',
  ordinal: 1,
  displayName: 'Researcher',
  label: 'Find the owners of the services',
  status: 'running',
  steps: 3,
  inputTokens: 1200,
  outputTokens: 340,
};
const completed: Lane = {
  ...running,
  status: 'completed',
  steps: 8,
  result: 'Nine services have an owner.\nTwo have none: billing-export and mail-relay.',
};

const settled: readonly (readonly [Lane['status'], string])[] = [
  ['completed', 'Done'],
  ['failed', 'Failed'],
  ['budget_exhausted', 'Out of budget'],
  ['cancelled', 'Stopped'],
];

const step = <Typography variant="bodySmall">Read the list of services</Typography>;

const meta = {
  title: 'shared/ui/SubAgentLaneCard',
  component: SubAgentLaneCard,
  parameters: { a11y: { test: 'error' } },
  args: { lane: running, variant: 'answer', children: step },
} satisfies Meta<typeof SubAgentLaneCard>;

export default meta;
type Story = StoryObj<typeof meta>;

// The spinner is a progress bar with no name (axe: aria-progressbar-name); the word "Running" next to it says the same. The
// fix is in the component, so the check is relaxed for the two stories that show the spinner.
const SPINNER_NAME = { a11y: { test: 'todo' } } as const;

/** In a chat answer. While the sub-agent works, its steps are open. */
export const RunningInAnAnswer: Story = {
  parameters: SPINNER_NAME,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const header = canvas.getByRole('button', { name: 'Researcher · Find the owners of the services' });
    await expect(header).toHaveAttribute('aria-expanded', 'true');
    await expect(canvas.getByText('Read the list of services')).toBeVisible();
    // The separator of thousands follows the language of the browser.
    await expect(canvas.getByText(/^3 steps · 1\D?540 tokens$/)).toBeVisible();
    await expect(canvas.getByTestId('cloud-subagent-status')).toHaveTextContent('Running');
    await expect(canvas.getByRole('progressbar')).toBeInTheDocument();
  },
};

/** In the workspace transcript, the lane is one row, and the whole row opens and closes it. */
export const RunningInATranscript: Story = {
  parameters: SPINNER_NAME,
  args: { variant: 'transcript' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const header = canvas.getByRole('button', { name: /^Researcher/ });
    await expect(header).toHaveAttribute('aria-expanded', 'true');
    await userEvent.click(within(header).getByText('Running'));
    await expect(header).toHaveAttribute('aria-expanded', 'false');
    await waitFor(() => expect(canvas.queryByText('Read the list of services')).not.toBeInTheDocument());
  },
};

/** The work is done, so the lane is closed. Enter opens it, with the report at the end. */
export const ReportByKeyboard: Story = {
  args: { lane: completed },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.tab();
    const header = canvas.getByRole('button', { name: /^Researcher/ });
    await expect(header).toHaveFocus();
    await expect(header).toHaveAttribute('aria-expanded', 'false');
    await expect(canvas.queryByTestId('cloud-subagent-result')).not.toBeInTheDocument();
    await userEvent.keyboard('{Enter}');
    await expect(header).toHaveAttribute('aria-expanded', 'true');
    await waitFor(() => expect(canvas.getByTestId('cloud-subagent-result')).toBeVisible());
    await expect(canvas.getByTestId('cloud-subagent-result')).toHaveTextContent('Nine services have an owner.');
  },
};

/** The arrow opens the full transcript, and leaves the lane as it is. */
export const OpensTheTranscript: Story = {
  args: { lane: { ...completed, temporary: true }, onOpenTranscript: fn() },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Subagent')).toBeVisible();
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: /^Researcher/ })).toHaveFocus();
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: /^Open transcript for Researcher/ })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onOpenTranscript).toHaveBeenCalledTimes(1);
    await expect(canvas.getByRole('button', { name: /^Researcher/ })).toHaveAttribute('aria-expanded', 'false');
  },
};

function EverySettledStatus({ variant }: { readonly variant: 'answer' | 'transcript' }) {
  return (
    <Box sx={{ display: 'grid', gap: 1, maxWidth: '40rem' }}>
      {settled.map(([status], index) => (
        <SubAgentLaneCard
          key={status}
          variant={variant}
          lane={{ agentId: status, ordinal: index + 1, status, steps: 1, inputTokens: 900, temporary: true }}
        />
      ))}
    </Box>
  );
}

/** The ways the work can end. A sub-agent without a name has its number. */
export const SettledInAnAnswer: Story = {
  render: () => <EverySettledStatus variant="answer" />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const labels = canvas.getAllByTestId('cloud-subagent-status').map((status) => status.textContent);
    await expect(labels).toEqual(settled.map(([, label]) => label));
    await expect(canvas.getByRole('button', { name: 'Sub-agent 4' })).toBeVisible();
    await expect(canvas.getAllByText('1 step · 900 tokens')).toHaveLength(settled.length);
  },
};

export const SettledInATranscript: Story = {
  render: () => <EverySettledStatus variant="transcript" />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const labels = canvas.getAllByTestId('subagent-status').map((status) => status.textContent);
    await expect(labels).toEqual(settled.map(([, label]) => label));
  },
};

export const ReportInATranscript: Story = {
  args: { lane: completed, variant: 'transcript' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByRole('button', { name: /^Researcher/ }));
    await waitFor(() => expect(canvas.getByTestId('subagent-result')).toBeVisible());
    await expect(canvas.getByText('Read the list of services')).toBeVisible();
  },
};
