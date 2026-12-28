import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, within } from 'storybook/test';

import { KeepReadySwitch } from './KeepReadySwitch';
import { ToolCard } from './ToolCard';
import type { ToolCardProps } from './ToolCard.types';

/**
 * The "Keep ready" row of a toolkit card (ADR-0073). The header of the card has a
 * fixed height, so the row used to run out of the card, over the next heading and
 * onto the next card. These stories measure it.
 */
const sample = (name: string): ToolCardProps => ({
  tool: { id: '00000001-0000-4000-8001-000000000000', type: 'github', name, settings: {} },
  context: { viewMode: 'Owner' },
  disassociate: { onDisassociateTool: fn() },
  variables: { onChangeVariable: fn() },
  toolSelection: { onSelectedToolsChange: fn() },
  keepReadySlot: (
    <KeepReadySwitch
      name="toolkit-story"
      displayName={name}
      checked
      onCheckedChange={fn()}
      tokens={16050}
    />
  ),
});

function Surface({ width, ...props }: ToolCardProps & { readonly width: number }) {
  return (
    <Box sx={{ width, maxWidth: '100%' }}>
      <ToolCard {...props} />
      <Box
        data-testid="next-heading"
        sx={{ marginTop: 1 }}
      >
        INTERNAL TOOLS
      </Box>
    </Box>
  );
}

const meta = {
  title: 'features/agents/ToolCard keep ready',
  component: Surface,
  parameters: { a11y: { test: 'error' } },
} satisfies Meta<typeof Surface>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The row lies inside the card, under the header, with its switch in it, and above the next heading. */
async function rowIsInsideTheCard(canvasElement: HTMLElement): Promise<void> {
  const canvas = within(canvasElement);
  const card = canvas.getByTestId('agent-toolkit-card').getBoundingClientRect();
  const row = canvas.getByTestId('agent-toolkit-keep-ready-row').getBoundingClientRect();
  const header = canvas.getByTestId('keep-ready-toolkit-story').getBoundingClientRect();
  const next = canvas.getByTestId('next-heading').getBoundingClientRect();
  const toggle = canvas.getByRole('checkbox', { name: /Keep .* ready/ }).getBoundingClientRect();
  await expect(row.top).toBeGreaterThanOrEqual(card.top);
  await expect(row.bottom).toBeLessThanOrEqual(card.bottom + 1);
  await expect(row.left).toBeGreaterThanOrEqual(card.left);
  await expect(row.right).toBeLessThanOrEqual(card.right + 1);
  await expect(header.bottom).toBeLessThanOrEqual(row.bottom + 1);
  await expect(card.bottom).toBeLessThanOrEqual(next.top);
  await expect(toggle.right).toBeLessThanOrEqual(row.right + 1);
  await expect(toggle.left).toBeGreaterThanOrEqual(row.left);
}

export const InsideTheCard: Story = {
  args: { ...sample('autotest_docs_github'), width: 560 },
  play: ({ canvasElement }) => rowIsInsideTheCard(canvasElement),
};

export const LongName: Story = {
  args: {
    ...sample('a_toolkit_with_a_very_long_name_that_does_not_fit_in_one_line_of_the_card_at_all'),
    width: 560,
  },
  play: ({ canvasElement }) => rowIsInsideTheCard(canvasElement),
};

export const NarrowPhone: Story = {
  args: { ...sample('autotest_docs_github'), width: 358 },
  play: ({ canvasElement }) => rowIsInsideTheCard(canvasElement),
};
