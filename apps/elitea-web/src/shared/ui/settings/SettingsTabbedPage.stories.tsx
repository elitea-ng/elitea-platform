import { useState } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, within } from 'storybook/test';

import { SettingsTabbedPage, type SettingsTabDefinition } from './SettingsTabbedPage';

type Part = 'outgoing' | 'incoming';

const TABS: SettingsTabDefinition<Part>[] = [
  { id: 'outgoing', label: 'Outgoing', render: () => <p>The webhooks the platform sends.</p> },
  { id: 'incoming', label: 'Incoming', render: () => <p>The webhooks others call to start a run.</p> },
];

function Page({ start, showStrip = true }: { readonly start: Part; readonly showStrip?: boolean }) {
  const [active, setActive] = useState<Part>(start);
  return (
    <Box sx={{ height: '16rem' }}>
      <SettingsTabbedPage tabs={TABS} active={active} fallback={TABS[0]!} showStrip={showStrip} ariaLabel="Webhooks" onSelect={setActive} />
    </Box>
  );
}

const meta = {
  title: 'shared/ui/SettingsTabbedPage',
  component: Page,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
  args: { start: 'outgoing' },
} satisfies Meta<typeof Page>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The open tab is selected, and its part is the tab panel. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(await canvas.findByRole('tab', { name: 'Outgoing' })).toHaveAttribute('aria-selected', 'true');
    await expect(canvas.getByRole('tabpanel', { name: 'Outgoing' })).toBeVisible();
  },
};

/** Arrow keys move the focus between the tabs and Enter opens the focused one (manual activation, as the tab pattern allows); the other part replaces the first. */
export const SwitchesWithTheKeyboard: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const first = await canvas.findByRole('tab', { name: 'Outgoing' });
    first.focus();
    await userEvent.keyboard('{ArrowRight}');
    await expect(canvas.getByRole('tab', { name: 'Incoming' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(await canvas.findByText('The webhooks others call to start a run.')).toBeVisible();
    await expect(canvas.queryByText('The webhooks the platform sends.')).not.toBeInTheDocument();
  },
};

/** One visible part: no strip and no tab panel. */
export const NoChoice: Story = {
  args: { showStrip: false },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).queryByRole('tablist')).not.toBeInTheDocument();
  },
};
