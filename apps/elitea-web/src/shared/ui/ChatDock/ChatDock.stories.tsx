import OpenInFullIcon from '@mui/icons-material/OpenInFull';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { ChatDock } from '.';

const meta = {
  title: 'shared/ui/ChatDock',
  component: ChatDock,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
  args: {
    open: true,
    onClose: fn(),
    docked: true,
    title: 'Ask about this inventory',
    dockedWidth: '26rem',
    closeLabel: 'Close the chat',
    'data-testid': 'chat-dock',
    children: (
      <Box sx={{ padding: 2 }}>
        <Typography variant="bodyMedium">Which services have no owner?</Typography>
      </Box>
    ),
  },
} satisfies Meta<typeof ChatDock>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Beside the page on a wide screen, at a fixed width: a named region with no edge to drag. */
export const Docked: Story = {
  args: {
    actions: (
      <IconButton size="small" aria-label="Expand">
        <OpenInFullIcon fontSize="small" />
      </IconButton>
    ),
  },
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    const dock = within(body.getByRole('region', { name: 'Ask about this inventory' }));
    await expect(dock.getByRole('button', { name: 'Expand' })).toBeVisible();
    await expect(dock.queryByRole('separator')).not.toBeInTheDocument();
    await userEvent.click(dock.getByRole('button', { name: 'Close the chat' }));
    await expect(args.onClose).toHaveBeenCalledTimes(1);
  },
};

/** With bounds, the user can make it wider. The arrow keys move the edge, and the page gets each new width. */
export const ResizedByKeyboard: Story = {
  args: { dockedWidth: { initial: 480, min: 352, max: 800 }, onDockedWidth: fn() },
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.tab();
    const edge = body.getByRole('separator', { name: 'Resize Ask about this inventory' });
    await expect(edge).toHaveFocus();
    await userEvent.keyboard('{ArrowLeft}');
    await expect(edge).toHaveAttribute('aria-valuenow', '504');
    await expect(args.onDockedWidth).toHaveBeenLastCalledWith(504);
  },
};

/** No room beside the page: a dialog over it, which Escape closes. */
export const OverThePage: Story = {
  args: { docked: false },
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await expect(body.getByRole('dialog', { name: 'Ask about this inventory' })).toBeVisible();
    await userEvent.keyboard('{Escape}');
    await expect(args.onClose).toHaveBeenCalledTimes(1);
  },
};
