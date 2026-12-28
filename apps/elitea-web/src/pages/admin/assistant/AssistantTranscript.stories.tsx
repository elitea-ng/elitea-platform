import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { STORY_VARIANTS } from '@/test/storyVariants';

import { AssistantTranscript } from './AssistantTranscript';
import type { TurnState } from './assistantTurn';

/** The conversation of the console assistant's panel, without a server: a question, an answer whose image and outside link are left out, and a plan card. */
const TURN: TurnState = {
  running: false,
  streamed: true,
  items: [
    { kind: 'user', id: 'q', text: 'Set a monthly budget of 500 for Team Blue' },
    {
      kind: 'answer',
      id: 'a1',
      text: 'I made a plan.\n\n![chart](https://example.invalid/chart.png)\n\nSee [the vendor page](https://example.invalid/login) and [Budgets](/console/budgets).',
    },
    {
      kind: 'plan',
      id: 'p1',
      plan: {
        id: 'pl_0123456789abcdef0123456789abcdef',
        title: 'Set a monthly budget of 500 for Team Blue',
        steps: ['Set the monthly budget', 'Add an alert at 80 percent'],
        warnings: ['Sends an e-mail to the project owner'],
        expiresAt: '2030-01-01T12:00:00Z',
      },
    },
  ],
};

const meta = {
  title: 'pages/admin/AssistantTranscript',
  component: AssistantTranscript,
  args: { turn: TURN, onNavigate: fn(), onReviewPlan: fn() },
  parameters: { a11y: { test: 'error' } },
  globals: { ...STORY_VARIANTS.dark },
} satisfies Meta<typeof AssistantTranscript>;

export default meta;
type Story = StoryObj<typeof meta>;

export const WithPlanCard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.queryByRole('img')).toBeNull();
    await expect(canvas.getAllByRole('link')).toHaveLength(1);
    await expect(canvas.getByTestId('assistant-plan-card')).toBeInTheDocument();
    await userEvent.click(canvas.getByRole('button', { name: 'Review plan' }));
    await expect(args.onReviewPlan).toHaveBeenCalledWith('pl_0123456789abcdef0123456789abcdef');
  },
};

export const WithPlanCardLight: Story = { globals: { ...STORY_VARIANTS.light } };

export const Working: Story = { args: { turn: { ...TURN, running: true } } };
