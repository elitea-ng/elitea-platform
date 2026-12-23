import CloseIcon from '@mui/icons-material/Close';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { Monogram } from '@/shared/ui/Monogram';

import { AgentRoster, AgentRosterRow, ROSTER_AVATAR_SIZE } from '.';

interface Member {
  readonly name: string;
  readonly detail?: string;
  readonly lead?: boolean;
}

interface TeamProps {
  readonly members: readonly Member[];
  /** Without it the rows have no actions, as in the import preview. */
  readonly onRemove?: (name: string) => void;
}

function Team({ members, onRemove }: TeamProps) {
  return (
    <AgentRoster label="Members of Release team">
      {members.map(({ name, detail, lead }) => (
        <AgentRosterRow
          key={name}
          face={<Monogram name={name} size={ROSTER_AVATAR_SIZE} />}
          name={name}
          detail={detail}
          lead={lead}
          actions={
            onRemove && (
              <IconButton
                size="small"
                aria-label={`Remove ${name}`}
                onClick={() => {
                  onRemove(name);
                }}
              >
                <CloseIcon fontSize="small" />
              </IconButton>
            )
          }
        />
      ))}
    </AgentRoster>
  );
}

const meta = {
  title: 'shared/ui/AgentRoster',
  component: Team,
  parameters: { a11y: { test: 'error' } },
  args: {
    members: [
      { name: 'Release manager', detail: 'Plans the release and gives the work to the team', lead: true },
      { name: 'Test writer', detail: 'Writes the regression tests' },
      { name: 'Reviewer' },
    ],
  },
  decorators: [
    (Story) => (
      <Box sx={{ maxWidth: '30rem' }}>
        <Story />
      </Box>
    ),
  ],
} satisfies Meta<typeof Team>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Only the lead has the badge. An agent without a description has one line. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const list = within(within(canvasElement).getByRole('list', { name: 'Members of Release team' }));
    const [lead, writer, reviewer] = list.getAllByRole('listitem');
    if (!lead || !writer || !reviewer) throw new Error('the list must have three rows');
    await expect(within(lead).getByText('Lead')).toBeVisible();
    await expect(list.getAllByText('Lead')).toHaveLength(1);
    await expect(within(writer).getByText('Writes the regression tests')).toBeVisible();
    await expect(within(reviewer).queryByRole('button')).not.toBeInTheDocument();
    await expect(reviewer.clientHeight).toBeLessThanOrEqual(writer.clientHeight);
  },
};

/** Tab goes from the action of one row to the action of the next one. */
export const ActionsByKeyboard: Story = {
  args: { onRemove: fn() },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Remove Release manager' })).toHaveFocus();
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Remove Test writer' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onRemove).toHaveBeenCalledWith('Test writer');
  },
};

const LONG_NAME = 'Agent that compares the contracts of all the regions with the template';

/** A long name is cut. The badge and the action stay in the row. */
export const LongNames: Story = {
  args: {
    members: [
      { name: LONG_NAME, detail: `${LONG_NAME} and makes a list of the differences for the lawyers`, lead: true },
    ],
    onRemove: fn(),
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const name = canvas.getByText(LONG_NAME);
    await expect(name.scrollWidth).toBeGreaterThan(name.clientWidth);
    const row = canvas.getByRole('listitem').getBoundingClientRect();
    await expect(canvas.getByText('Lead').getBoundingClientRect().right).toBeLessThan(row.right);
    await expect(canvas.getByRole('button').getBoundingClientRect().right).toBeLessThanOrEqual(row.right);
  },
};
