import RefreshOutlinedIcon from '@mui/icons-material/RefreshOutlined';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { ResizableDrawer, ResizableDrawerBody, ResizableDrawerHeader } from '.';

const onClose = fn();

const body = (
  <ResizableDrawerBody>
    <Typography variant="bodyMedium">The panel content scrolls under the header.</Typography>
  </ResizableDrawerBody>
);

const meta = {
  title: 'shared/ui/ResizableDrawer',
  component: ResizableDrawer,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
  args: {
    open: true,
    onClose,
    'aria-label': 'User activity',
    width: '40rem',
    children: (
      <>
        <ResizableDrawerHeader title="User activity" onClose={onClose} />
        {body}
      </>
    ),
  },
} satisfies Meta<typeof ResizableDrawer>;

export default meta;
type Story = StoryObj<typeof meta>;

/** A fixed width beside the page, the title only. */
export const Fixed: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement.ownerDocument.body);
    await expect(canvas.getByRole('heading', { level: 2, name: 'User activity' })).toBeVisible();
    await expect(canvas.queryByRole('separator')).toBeNull();
  },
};

/** The admin panels: over the page with a backdrop, a subtitle and an action. */
export const ModalWithSubtitleAndActions: Story = {
  args: {
    modal: true,
    children: (
      <>
        <ResizableDrawerHeader
          title="User activity"
          subtitle="ann@example.com (ID: 7)"
          actions={
            <IconButton color="tertiary" aria-label="Refresh">
              <RefreshOutlinedIcon fontSize="small" />
            </IconButton>
          }
          onClose={onClose}
        />
        {body}
      </>
    ),
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement.ownerDocument.body);
    await expect(canvas.getByRole('dialog', { name: 'User activity' })).toBeVisible();
    await expect(canvas.getByText('ann@example.com (ID: 7)')).toBeVisible();
    await userEvent.click(canvas.getByRole('button', { name: 'Close' }));
    await expect(onClose).toHaveBeenCalled();
  },
};

/** The DeepWiki chat: the edge drags and the arrow keys move it. */
export const Resizable: Story = {
  render: () => (
    <ResizableDrawer open onClose={onClose} initialWidth={480} minWidth={352} maxWidth={800} aria-label="Wiki chat">
      <ResizableDrawerHeader title="Wiki chat" onClose={onClose} />
      {body}
    </ResizableDrawer>
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement.ownerDocument.body);
    const handle = canvas.getByRole('separator', { name: 'Resize Wiki chat' });
    handle.focus();
    await userEvent.keyboard('{ArrowLeft}');
    await expect(handle).toHaveAttribute('aria-valuenow', '504');
  },
};

/** A long title wraps and keeps the close button in the panel. */
export const LongTitle: Story = {
  args: {
    width: '22rem',
    children: (
      <>
        <ResizableDrawerHeader
          title="Member budgets — a project with a very long name that does not fit"
          onClose={onClose}
        />
        {body}
      </>
    ),
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement.ownerDocument.body);
    await expect(canvas.getByRole('button', { name: 'Close' })).toBeVisible();
  },
};
